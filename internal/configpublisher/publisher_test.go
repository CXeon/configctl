package configpublisher

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// putFixture writes raw bytes at key, bypassing the publisher under test.
func putFixture(t *testing.T, client *clientv3.Client, key, value string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.Put(ctx, key, value)
	require.NoError(t, err)
}

// TestPublishWritesCompleteReleaseBeforeActivating verifies every
// configuration value and the manifest exist below the releases subtree before
// the project-level active key names the release.
func TestPublishWritesCompleteReleaseBeforeActivating(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))
	require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	manifest := getManifest(t, client, compiled.Scope, releaseOne)
	require.Len(t, manifest.Entries, len(compiled.Configs))
	for _, entry := range manifest.Entries {
		payload := getValue(t, client, configKey(t, compiled.Scope, releaseOne, entry))
		require.Equal(t, entry.SHA256, configdist.Checksum([]byte(payload)))
	}
}

// TestPublishFailureLeavesActiveUnchanged verifies a compiled project whose
// declared checksum does not match its payload is rejected before any key is
// written.
func TestPublishFailureLeavesActiveUnchanged(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	activateFixture(t, client, compiled.Scope, releaseOne)
	compiled.Configs[0].SHA256 = "invalid"
	err := publisher.Publish(context.Background(), compiled, releaseTwo, time.Unix(100, 0))
	require.Error(t, err)
	require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
}

// TestPublishRejectsDifferentPayloadAtExistingReleaseKey verifies the
// releases subtree is immutable: a release key that already holds different
// bytes rejects the publish with ErrReleaseConflict and aborts without
// writing any further release key or the active key.
func TestPublishRejectsDifferentPayloadAtExistingReleaseKey(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	activateFixture(t, client, compiled.Scope, releaseOne)

	conflicting := compiledProjectFixture(t)
	conflicting.Configs[0].Data = map[string]any{
		"secret": "conflicting-payload-marker",
		"server": map[string]any{"port": float64(9999)},
	}
	reencodeConfig(t, &conflicting.Configs[0])

	entry := configdist.ManifestEntry{
		Service:   conflicting.Configs[0].Target.Service,
		Color:     conflicting.Configs[0].Target.Color,
		Namespace: conflicting.Configs[0].Target.Namespace,
	}
	existingKey := configKey(t, conflicting.Scope, releaseTwo, entry)
	putFixture(t, client, existingKey, string(compiled.Configs[0].Payload))

	err := publisher.Publish(context.Background(), conflicting, releaseTwo, time.Unix(100, 0))
	require.ErrorIs(t, err, ErrReleaseConflict)
	require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	require.Equal(t, string(compiled.Configs[0].Payload), getValue(t, client, existingKey))
	requireMissing(t, client, configKey(t, compiled.Scope, releaseTwo, configdist.ManifestEntry{
		Service:   compiled.Configs[1].Target.Service,
		Color:     compiled.Configs[1].Target.Color,
		Namespace: compiled.Configs[1].Target.Namespace,
	}))
	manifestKey, merr := configdist.ManifestKey(compiled.Scope, releaseTwo)
	require.NoError(t, merr)
	requireMissing(t, client, manifestKey)
}

// TestConcurrentActiveChangeMakesPublishFailCAS pauses the publisher right
// before its activation transaction, changes the active key through a second
// client and verifies the publish fails with ErrConcurrentPublish while the
// second client's value survives.
func TestConcurrentActiveChangeMakesPublishFailCAS(t *testing.T) {
	endpoints := startEmbeddedEtcd(t)
	client := newTestClient(t, endpoints)
	second := newTestClient(t, endpoints)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	activateFixture(t, client, compiled.Scope, releaseOne)

	publisher.beforeActivate = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := second.Put(ctx, activeKey(t, compiled.Scope), releaseThree)
		if err != nil {
			t.Errorf("concurrent active change failed: %v", err)
		}
	}

	err := publisher.Publish(context.Background(), compiled, releaseTwo, time.Unix(100, 0))
	require.ErrorIs(t, err, ErrConcurrentPublish)
	require.Equal(t, releaseThree, getValue(t, client, activeKey(t, compiled.Scope)))
}

// TestPublishingIdenticalReleaseIsIdempotent verifies publishing the exact
// same release twice succeeds — even with a different wall-clock timestamp —
// and leaves one consistent release subtree without rewriting the manifest.
func TestPublishingIdenticalReleaseIsIdempotent(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	firstTime := time.Unix(100, 0).UTC()
	secondTime := time.Unix(200, 0).UTC()
	require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, firstTime))
	require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, secondTime))
	require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	manifest := getManifest(t, client, compiled.Scope, releaseOne)
	require.True(t, manifest.CreatedAt.Equal(firstTime), "idempotent retry must keep original CreatedAt")
	require.Len(t, manifest.Entries, len(compiled.Configs))
	for _, entry := range manifest.Entries {
		payload := getValue(t, client, configKey(t, compiled.Scope, releaseOne, entry))
		require.Equal(t, entry.SHA256, configdist.Checksum([]byte(payload)))
	}
}

// TestRollbackVerifiesManifestAndCASUpdatesActive verifies rollback points the
// active key back to a previously published release without rewriting any
// release entry.
func TestRollbackVerifiesManifestAndCASUpdatesActive(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))
	require.NoError(t, publisher.Publish(context.Background(), compiled, releaseTwo, time.Unix(200, 0)))
	require.Equal(t, releaseTwo, getValue(t, client, activeKey(t, compiled.Scope)))

	require.NoError(t, publisher.Rollback(context.Background(), compiled.Scope, releaseOne))
	require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))

	for _, releaseID := range []string{releaseOne, releaseTwo} {
		manifest := getManifest(t, client, compiled.Scope, releaseID)
		require.Len(t, manifest.Entries, len(compiled.Configs))
		for _, entry := range manifest.Entries {
			payload := getValue(t, client, configKey(t, compiled.Scope, releaseID, entry))
			require.Equal(t, entry.SHA256, configdist.Checksum([]byte(payload)))
		}
	}
}

// TestRollbackRejectsMissingOrCorruptRelease verifies rollback refuses
// releases whose manifest is absent or unreadable and releases whose stored
// configuration no longer matches the manifest checksum, leaving active
// unchanged.
func TestRollbackRejectsMissingOrCorruptRelease(t *testing.T) {
	t.Run("missing manifest", func(t *testing.T) {
		client := newEmbeddedEtcdClient(t)
		publisher := New(client)
		compiled := compiledProjectFixture(t)
		require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))

		err := publisher.Rollback(context.Background(), compiled.Scope, releaseTwo)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
		require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	})

	t.Run("corrupt manifest", func(t *testing.T) {
		client := newEmbeddedEtcdClient(t)
		publisher := New(client)
		compiled := compiledProjectFixture(t)
		require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))

		manifestKey, err := configdist.ManifestKey(compiled.Scope, releaseOne)
		require.NoError(t, err)
		putFixture(t, client, manifestKey, "not-a-json-object")

		err = publisher.Rollback(context.Background(), compiled.Scope, releaseOne)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
		require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	})

	t.Run("corrupt configuration", func(t *testing.T) {
		client := newEmbeddedEtcdClient(t)
		publisher := New(client)
		compiled := compiledProjectFixture(t)
		require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))

		manifest := getManifest(t, client, compiled.Scope, releaseOne)
		putFixture(t, client, configKey(t, compiled.Scope, releaseOne, manifest.Entries[0]), `{"tampered":true}`)

		err := publisher.Rollback(context.Background(), compiled.Scope, releaseOne)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
		require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	})

	t.Run("manifest release id or scope mismatch", func(t *testing.T) {
		client := newEmbeddedEtcdClient(t)
		publisher := New(client)
		compiled := compiledProjectFixture(t)
		require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))

		// Write a valid manifest for releaseOne under releaseTwo's manifest key.
		manifestOne := getManifest(t, client, compiled.Scope, releaseOne)
		rawOne, err := configdist.Encode(manifestOne)
		require.NoError(t, err)
		manifestTwoKey, err := configdist.ManifestKey(compiled.Scope, releaseTwo)
		require.NoError(t, err)
		putFixture(t, client, manifestTwoKey, string(rawOne))

		err = publisher.Rollback(context.Background(), compiled.Scope, releaseTwo)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
		require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))

		// Now match releaseID but mismatch scope.
		wrongScope := manifestOne
		wrongScope.ReleaseID = releaseTwo
		wrongScope.SourceCommit = releaseTwo
		wrongScope.Scope.Project = "other-project"
		rawWrongScope, err := configdist.Encode(wrongScope)
		require.NoError(t, err)
		putFixture(t, client, manifestTwoKey, string(rawWrongScope))

		err = publisher.Rollback(context.Background(), compiled.Scope, releaseTwo)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
		require.Equal(t, releaseOne, getValue(t, client, activeKey(t, compiled.Scope)))
	})

	t.Run("manifest entry size mismatch", func(t *testing.T) {
		client := newEmbeddedEtcdClient(t)
		publisher := New(client)
		compiled := compiledProjectFixture(t)
		require.NoError(t, publisher.Publish(context.Background(), compiled, releaseOne, time.Unix(100, 0)))

		manifest := getManifest(t, client, compiled.Scope, releaseOne)
		manifest.Entries[0].Size++
		raw, err := configdist.Encode(manifest)
		require.NoError(t, err)
		manifestKey, err := configdist.ManifestKey(compiled.Scope, releaseOne)
		require.NoError(t, err)
		putFixture(t, client, manifestKey, string(raw))

		err = publisher.Rollback(context.Background(), compiled.Scope, releaseOne)
		require.ErrorIs(t, err, ErrInvalidExistingRelease)
	})
}

// TestReleaseConflictErrorDoesNotContainPayload verifies conflict errors
// identify the conflicting key without ever quoting configuration content.
func TestReleaseConflictErrorDoesNotContainPayload(t *testing.T) {
	client := newEmbeddedEtcdClient(t)
	publisher := New(client)
	compiled := compiledProjectFixture(t)
	activateFixture(t, client, compiled.Scope, releaseOne)

	conflicting := compiledProjectFixture(t)
	conflicting.Configs[0].Data = map[string]any{
		"secret": "conflict-secret-marker",
		"server": map[string]any{"port": float64(9999)},
	}
	reencodeConfig(t, &conflicting.Configs[0])

	entry := configdist.ManifestEntry{
		Service:   conflicting.Configs[0].Target.Service,
		Color:     conflicting.Configs[0].Target.Color,
		Namespace: conflicting.Configs[0].Target.Namespace,
	}
	putFixture(t, client, configKey(t, conflicting.Scope, releaseTwo, entry), string(compiled.Configs[0].Payload))

	err := publisher.Publish(context.Background(), conflicting, releaseTwo, time.Unix(100, 0))
	require.ErrorIs(t, err, ErrReleaseConflict)
	require.NotEmpty(t, err.Error())
	require.NotContains(t, err.Error(), "conflict-secret-marker")
	require.NotContains(t, err.Error(), "fixture-clear-secret")
	require.NotContains(t, err.Error(), strings.TrimSpace(string(conflicting.Configs[0].Payload)))
}
