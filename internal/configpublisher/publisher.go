// Package configpublisher stores compiled configuration projects in etcd as
// immutable Git-SHA releases and moves the project-level active pointer
// between them. Release data below the releases subtree is write-once: a key
// that already exists is never overwritten, so one release id always
// addresses the same bytes and publishing the same release again is
// idempotent. Errors never quote configuration content.
package configpublisher

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/CXeon/configctl/internal/configcompiler"
	"github.com/CXeon/configctl/internal/configdist"
	clientv3 "go.etcd.io/etcd/client/v3"
)

var (
	// ErrReleaseConflict reports an attempt to store data at a release key
	// that already holds different bytes.
	ErrReleaseConflict = errors.New("configuration release conflicts with existing data")
	// ErrConcurrentPublish reports the project's active key changed between
	// the start of a publish or rollback and its activation transaction.
	ErrConcurrentPublish = errors.New("configuration active release changed concurrently")
	// ErrInvalidExistingRelease reports release data stored in etcd that
	// violates the release protocol.
	ErrInvalidExistingRelease = errors.New("existing configuration release is invalid")
)

const (
	// schemaVersion is the manifest schema every published release declares.
	schemaVersion = 1
	// immutableWriteRetries bounds the defensive retry loop of putImmutable.
	immutableWriteRetries = 3
)

// Publisher publishes immutable configuration releases and rolls the
// project-level active key between them. A Publisher is safe for concurrent
// use.
type Publisher struct {
	client         *clientv3.Client
	beforeActivate func()
}

// New returns a Publisher operating through client.
func New(client *clientv3.Client) *Publisher {
	return &Publisher{client: client}
}

// Publish stores every configuration value and the manifest of one compiled
// project below the releases subtree and only then activates the release by
// flipping the project-level active key.
//
// Before contacting etcd the compiled project is validated locally — scope,
// release id, non-empty and duplicate-free targets, deterministic payload
// bytes, declared checksums and manifest ordering — so an invalid project
// writes no key at all. Each value is stored immutably: a transaction writes
// only when its key does not exist, and an existing key must already hold
// byte-identical data or the publish aborts with ErrReleaseConflict. The
// manifest is written last under the same rule. Right before activation the
// stored manifest and every entry checksum are read back and verified; the
// active key is then swapped in one compare-and-set transaction that fails
// with ErrConcurrentPublish when another writer moved it in the meantime.
func (p *Publisher) Publish(ctx context.Context, compiled *configcompiler.CompiledProject, releaseID string, createdAt time.Time) error {
	manifest, manifestPayload, configs, err := buildRelease(compiled, releaseID, createdAt)
	if err != nil {
		return err
	}
	state, err := p.readActive(ctx, compiled.Scope)
	if err != nil {
		return err
	}
	for _, config := range configs {
		if err := p.putImmutable(ctx, config.key, config.payload); err != nil {
			return err
		}
	}
	manifestKey, err := configdist.ManifestKey(compiled.Scope, releaseID)
	if err != nil {
		return err
	}
	if err := p.putImmutableManifest(ctx, manifestKey, manifest, manifestPayload); err != nil {
		return err
	}
	if err := p.verifyRelease(ctx, compiled.Scope, releaseID, &manifest); err != nil {
		return err
	}
	return p.activate(ctx, compiled.Scope, releaseID, state)
}

// Rollback points the project-level active key back to an earlier release
// after reading and verifying the release's stored manifest and every entry
// checksum. It neither copies nor rewrites any release entry; the activation
// uses the same compare-and-set rule as Publish and fails with
// ErrConcurrentPublish when the active key moved concurrently.
func (p *Publisher) Rollback(ctx context.Context, scope configdist.ProjectScope, releaseID string) error {
	if _, err := configdist.ManifestKey(scope, releaseID); err != nil {
		return err
	}
	if err := p.verifyRelease(ctx, scope, releaseID, nil); err != nil {
		return err
	}
	state, err := p.readActive(ctx, scope)
	if err != nil {
		return err
	}
	return p.activate(ctx, scope, releaseID, state)
}

// preparedConfig pairs one validated configuration of a release with its
// release key and manifest entry.
type preparedConfig struct {
	key     string
	entry   configdist.ManifestEntry
	payload []byte
}

// buildRelease validates the compiled project locally and derives the
// manifest, its deterministic encoding and every prepared config write. It
// performs no I/O: any failure means the caller has not touched etcd yet.
func buildRelease(compiled *configcompiler.CompiledProject, releaseID string, createdAt time.Time) (configdist.Manifest, []byte, []preparedConfig, error) {
	if compiled == nil {
		return configdist.Manifest{}, nil, nil, errors.New("configpublisher: compiled project is nil")
	}
	// Key construction rejects invalid scopes and malformed release ids.
	if _, err := configdist.ManifestKey(compiled.Scope, releaseID); err != nil {
		return configdist.Manifest{}, nil, nil, err
	}
	if len(compiled.Configs) == 0 {
		return configdist.Manifest{}, nil, nil, errors.New("configpublisher: compiled project has no configurations")
	}

	configs := make([]preparedConfig, 0, len(compiled.Configs))
	seen := make(map[string]struct{}, len(compiled.Configs))
	for _, config := range compiled.Configs {
		normalized, err := configdist.RuntimeScope{
			ProjectScope: compiled.Scope,
			Service:      config.Target.Service,
			Color:        config.Target.Color,
			Namespace:    config.Target.Namespace,
		}.Normalize()
		if err != nil {
			return configdist.Manifest{}, nil, nil, err
		}
		identity := normalized.Service + "\x00" + normalized.Color + "\x00" + normalized.Namespace
		if _, duplicate := seen[identity]; duplicate {
			return configdist.Manifest{}, nil, nil, fmt.Errorf(
				"configpublisher: duplicate target service %q color %q namespace %q",
				normalized.Service, normalized.Color, normalized.Namespace)
		}
		seen[identity] = struct{}{}

		target := fmt.Sprintf("target service %q color %q namespace %q",
			normalized.Service, normalized.Color, normalized.Namespace)
		if len(config.Payload) == 0 {
			return configdist.Manifest{}, nil, nil, fmt.Errorf("configpublisher: %s has an empty payload", target)
		}
		if len(config.Payload) > configdist.MaxPayloadBytes {
			return configdist.Manifest{}, nil, nil, fmt.Errorf(
				"configpublisher: %s payload exceeds limit (%d > %d bytes)",
				target, len(config.Payload), configdist.MaxPayloadBytes)
		}
		encoded, err := configdist.Encode(config.Data)
		if err != nil {
			return configdist.Manifest{}, nil, nil, fmt.Errorf("configpublisher: %s: %w", target, err)
		}
		if !bytes.Equal(encoded, config.Payload) {
			return configdist.Manifest{}, nil, nil, fmt.Errorf(
				"configpublisher: %s payload is not the deterministic encoding of its data", target)
		}
		if configdist.Checksum(config.Payload) != config.SHA256 {
			return configdist.Manifest{}, nil, nil, fmt.Errorf(
				"configpublisher: %s declared checksum does not match its payload", target)
		}
		key, err := configdist.ConfigKey(normalized, releaseID)
		if err != nil {
			return configdist.Manifest{}, nil, nil, err
		}
		configs = append(configs, preparedConfig{
			key: key,
			entry: configdist.ManifestEntry{
				Service:   normalized.Service,
				Color:     normalized.Color,
				Namespace: normalized.Namespace,
				SHA256:    config.SHA256,
				Size:      len(config.Payload),
			},
			payload: config.Payload,
		})
	}

	entries := make([]configdist.ManifestEntry, len(configs))
	for index, config := range configs {
		entries[index] = config.entry
	}
	slices.SortFunc(entries, compareEntries)
	manifest := configdist.Manifest{
		SchemaVersion: schemaVersion,
		ReleaseID:     releaseID,
		SourceCommit:  releaseID,
		Scope:         compiled.Scope,
		CreatedAt:     createdAt,
		Entries:       entries,
	}
	if err := manifest.Validate(); err != nil {
		return configdist.Manifest{}, nil, nil, fmt.Errorf("configpublisher: %w", err)
	}
	manifestPayload, err := configdist.Encode(manifest)
	if err != nil {
		return configdist.Manifest{}, nil, nil, fmt.Errorf("configpublisher: %w", err)
	}
	if len(manifestPayload) > configdist.MaxPayloadBytes {
		return configdist.Manifest{}, nil, nil, fmt.Errorf(
			"configpublisher: manifest payload exceeds limit (%d > %d bytes)",
			len(manifestPayload), configdist.MaxPayloadBytes)
	}
	return manifest, manifestPayload, configs, nil
}

// compareEntries orders manifest entries by service, color and namespace.
// Duplicate targets are rejected before sorting, so the order is total.
func compareEntries(left, right configdist.ManifestEntry) int {
	if order := cmp.Compare(left.Service, right.Service); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Color, right.Color); order != 0 {
		return order
	}
	return cmp.Compare(left.Namespace, right.Namespace)
}

// activeState captures whether the project's active key exists and at which
// modification revision, so activation can compare-and-set against exactly
// the state observed before the release was written.
type activeState struct {
	exists      bool
	modRevision int64
}

// readActive returns the current state of the project's active key.
func (p *Publisher) readActive(ctx context.Context, scope configdist.ProjectScope) (activeState, error) {
	key, err := configdist.ActiveKey(scope)
	if err != nil {
		return activeState{}, err
	}
	resp, err := p.client.Get(ctx, key)
	if err != nil {
		return activeState{}, fmt.Errorf("configpublisher: read active key: %w", err)
	}
	if len(resp.Kvs) == 0 {
		return activeState{}, nil
	}
	return activeState{exists: true, modRevision: resp.Kvs[0].ModRevision}, nil
}

// putImmutable stores value at key without ever overwriting existing data:
// the transaction writes only when the key does not exist, and when it does
// exist the stored bytes must equal value or the write fails with
// ErrReleaseConflict. Payload bytes never appear in returned errors.
func (p *Publisher) putImmutable(ctx context.Context, key string, value []byte) error {
	for attempt := 0; ; attempt++ {
		resp, err := p.client.Txn(ctx).
			If(clientv3.Compare(clientv3.Version(key), "=", 0)).
			Then(clientv3.OpPut(key, string(value))).
			Else(clientv3.OpGet(key)).
			Commit()
		if err != nil {
			return fmt.Errorf("configpublisher: store %s: %w", key, err)
		}
		if resp.Succeeded {
			return nil
		}
		existing := resp.Responses[0].GetResponseRange().Kvs
		if len(existing) == 0 {
			// The compare and the read share one revision, so this branch is
			// unreachable unless the key was deleted between attempts; retry
			// the same immutable write a bounded number of times.
			if attempt >= immutableWriteRetries {
				return fmt.Errorf("configpublisher: store %s: key keeps disappearing", key)
			}
			continue
		}
		if !bytes.Equal(existing[0].Value, value) {
			return fmt.Errorf("%w: %s already holds different data", ErrReleaseConflict, key)
		}
		return nil
	}
}

// putImmutableManifest stores a release manifest without overwriting an
// existing manifest. If a manifest already exists at key, it is treated as an
// idempotent match when its validated release content (ignoring CreatedAt)
// equals expected; otherwise the publish aborts with ErrReleaseConflict.
func (p *Publisher) putImmutableManifest(ctx context.Context, key string, expected configdist.Manifest, value []byte) error {
	for attempt := 0; ; attempt++ {
		resp, err := p.client.Txn(ctx).
			If(clientv3.Compare(clientv3.Version(key), "=", 0)).
			Then(clientv3.OpPut(key, string(value))).
			Else(clientv3.OpGet(key)).
			Commit()
		if err != nil {
			return fmt.Errorf("configpublisher: store %s: %w", key, err)
		}
		if resp.Succeeded {
			return nil
		}
		existing := resp.Responses[0].GetResponseRange().Kvs
		if len(existing) == 0 {
			if attempt >= immutableWriteRetries {
				return fmt.Errorf("configpublisher: store %s: key keeps disappearing", key)
			}
			continue
		}
		if bytes.Equal(existing[0].Value, value) {
			return nil
		}
		stored, err := decodeManifest(existing[0].Value)
		if err != nil || !stored.EqualContent(expected) {
			return fmt.Errorf("%w: %s already holds different data", ErrReleaseConflict, key)
		}
		return nil
	}
}

func decodeManifest(raw []byte) (configdist.Manifest, error) {
	if _, err := configdist.DecodeObject(raw); err != nil {
		return configdist.Manifest{}, err
	}
	var manifest configdist.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return configdist.Manifest{}, err
	}
	if err := manifest.Validate(); err != nil {
		return configdist.Manifest{}, err
	}
	return manifest, nil
}

// verifyRelease re-reads a release from etcd and validates the stored
// manifest and the checksum/size of every configuration it lists. A non-nil
// expectedManifest must match the stored release content (ignoring CreatedAt).
// Every failure wraps ErrInvalidExistingRelease and reports only keys and
// identifiers.
func (p *Publisher) verifyRelease(ctx context.Context, scope configdist.ProjectScope, releaseID string, expectedManifest *configdist.Manifest) error {
	manifestKey, err := configdist.ManifestKey(scope, releaseID)
	if err != nil {
		return err
	}
	resp, err := p.client.Get(ctx, manifestKey)
	if err != nil {
		return fmt.Errorf("configpublisher: read manifest of release %s: %w", releaseID, err)
	}
	if len(resp.Kvs) == 0 {
		return fmt.Errorf("%w: release %s has no manifest", ErrInvalidExistingRelease, releaseID)
	}
	stored := resp.Kvs[0].Value
	if _, err := configdist.DecodeObject(stored); err != nil {
		return fmt.Errorf("%w: manifest of release %s is not a JSON object",
			ErrInvalidExistingRelease, releaseID)
	}
	var manifest configdist.Manifest
	if err := json.Unmarshal(stored, &manifest); err != nil {
		return fmt.Errorf("%w: manifest of release %s does not decode: %v",
			ErrInvalidExistingRelease, releaseID, err)
	}
	if err := manifest.Validate(); err != nil {
		return fmt.Errorf("%w: manifest of release %s: %w", ErrInvalidExistingRelease, releaseID, err)
	}
	if manifest.ReleaseID != releaseID {
		return fmt.Errorf("%w: manifest release id %s does not match requested release %s",
			ErrInvalidExistingRelease, manifest.ReleaseID, releaseID)
	}
	if manifest.Scope != scope {
		return fmt.Errorf("%w: manifest scope does not match project %s/%s/%s/%s",
			ErrInvalidExistingRelease, scope.Env, scope.Cluster, scope.Company, scope.Project)
	}
	if expectedManifest != nil && !manifest.EqualContent(*expectedManifest) {
		return fmt.Errorf("%w: manifest of release %s does not match the published manifest",
			ErrInvalidExistingRelease, releaseID)
	}
	for _, entry := range manifest.Entries {
		key, err := configdist.ConfigKey(configdist.RuntimeScope{
			ProjectScope: scope,
			Service:      entry.Service,
			Color:        entry.Color,
			Namespace:    entry.Namespace,
		}, releaseID)
		if err != nil {
			return err
		}
		resp, err := p.client.Get(ctx, key)
		if err != nil {
			return fmt.Errorf("configpublisher: read configuration of release %s: %w", releaseID, err)
		}
		if len(resp.Kvs) == 0 {
			return fmt.Errorf("%w: release %s is missing the configuration of service %q color %q namespace %q",
				ErrInvalidExistingRelease, releaseID, entry.Service, entry.Color, entry.Namespace)
		}
		if len(resp.Kvs[0].Value) != entry.Size {
			return fmt.Errorf("%w: release %s configuration of service %q color %q namespace %q size mismatch",
				ErrInvalidExistingRelease, releaseID, entry.Service, entry.Color, entry.Namespace)
		}
		if configdist.Checksum(resp.Kvs[0].Value) != entry.SHA256 {
			return fmt.Errorf("%w: release %s configuration of service %q color %q namespace %q fails its checksum",
				ErrInvalidExistingRelease, releaseID, entry.Service, entry.Color, entry.Namespace)
		}
	}
	return nil
}

// activate swaps the project-level active key to releaseID in one etcd
// transaction: the first publish compares against the key's absence, every
// later one against the modification revision captured before the release
// was written. A failed compare yields ErrConcurrentPublish. The
// beforeActivate hook, when set, runs immediately before the transaction and
// exists only to make concurrent-CAS tests deterministic.
func (p *Publisher) activate(ctx context.Context, scope configdist.ProjectScope, releaseID string, state activeState) error {
	key, err := configdist.ActiveKey(scope)
	if err != nil {
		return err
	}
	compare := clientv3.Compare(clientv3.Version(key), "=", 0)
	if state.exists {
		compare = clientv3.Compare(clientv3.ModRevision(key), "=", state.modRevision)
	}
	if p.beforeActivate != nil {
		p.beforeActivate()
	}
	resp, err := p.client.Txn(ctx).If(compare).Then(clientv3.OpPut(key, releaseID)).Commit()
	if err != nil {
		return fmt.Errorf("configpublisher: activate release %s: %w", releaseID, err)
	}
	if !resp.Succeeded {
		return fmt.Errorf("%w: active key of project %q changed", ErrConcurrentPublish, scope.Project)
	}
	return nil
}
