package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// TestHelpListsAllSubcommands pins the top-level help contract: the help
// command succeeds and its usage on stdout names every subcommand.
func TestHelpListsAllSubcommands(t *testing.T) {
	application := newTestApplication(t)
	exitCode := application.run(context.Background(), []string{"help"})
	require.Equal(t, 0, exitCode)
	for _, name := range []string{"validate", "render", "publish", "rollback"} {
		require.Contains(t, outputString(t, application.stdout), name)
	}
}

// TestHttpsEndpointPolicy pins the production endpoint policy: only https://
// endpoints with a non-empty host pass. This is the single enforcement point
// of the internal-mTLS etcd rule, so relaxing it would otherwise let
// ETCD_USERNAME/ETCD_PASSWORD leave the machine over a plaintext connection
// without any test turning red.
func TestHttpsEndpointPolicy(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		accepted bool
	}{
		{"https endpoint accepted", "https://etcd-1.internal:2379", true},
		{"https without host rejected", "https://", false},
		{"https with port only rejected", "https://:2379", false},
		{"http endpoint rejected", "http://etcd-1.internal:2379", false},
		{"schemeless endpoint rejected", "etcd-1.internal:2379", false},
		{"empty endpoint rejected", "", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := httpsEndpoint(testCase.endpoint)
			if testCase.accepted {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestValidateDoesNotConstructEtcdClient(t *testing.T) {
	application := newTestApplication(t)
	application.newEtcdClient = func(etcdOptions) (*clientv3.Client, error) {
		t.Fatal("validate must not connect to etcd")
		return nil, nil
	}
	exitCode := application.run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
	})
	require.Equal(t, 0, exitCode)
}

func TestValidateRejectsInvalidScopeAndEmptyProject(t *testing.T) {
	t.Run("malformed scope returns usage error", func(t *testing.T) {
		application := newTestApplication(t)
		exitCode := application.run(context.Background(), []string{
			"validate", "--root", fixtureRoot(t), "--env", "../bad", "--cluster", "china", "--company", "acme", "--project", "account",
		})
		require.Equal(t, 2, exitCode)
	})
	t.Run("project with no services fails validation", func(t *testing.T) {
		application := newTestApplication(t)
		emptyProject := writeSourceTree(t, map[string]string{
			"_project/clear/application.yaml": "log:\n  level: info\n",
		})
		exitCode := application.run(context.Background(), []string{
			"validate", "--root", emptyProject, "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
		})
		require.Equal(t, 1, exitCode)
	})
}

func TestRenderPrintsOnlyRedactedConfiguration(t *testing.T) {
	application := newTestApplication(t)
	exitCode := application.run(context.Background(), []string{
		"render", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
		"--service", "user", "--color", "blue", "--namespace", "application",
	})
	require.Equal(t, 0, exitCode)
	require.Contains(t, outputString(t, application.stdout), "<redacted>")
	require.NotContains(t, outputString(t, application.stdout), "actual-secret")
	require.NotContains(t, outputString(t, application.stderr), "actual-secret")
}

func TestPublishThenRollbackUpdatesActiveAndReleasePayloads(t *testing.T) {
	application, endpoints := newPublishingTestApplication(t)
	raw := newRawEtcdClient(t, endpoints)
	root := publishingFixtureRoot(t, "one")

	require.Equal(t, 0, application.run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	activeRelease, data := readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseOne, activeRelease)
	require.Equal(t, "one", data["version"])

	writePublishedVersion(t, root, "two")
	require.Equal(t, 0, application.run(context.Background(), publishArgs(root, endpoints, releaseTwo)))
	activeRelease, data = readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseTwo, activeRelease)
	require.Equal(t, "two", data["version"])

	require.Equal(t, 0, application.run(context.Background(), rollbackArgs(endpoints, releaseOne)))
	activeRelease, data = readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseOne, activeRelease)
	require.Equal(t, "one", data["version"])
}

func TestPublishRetryWithAdvancingClockIsIdempotent(t *testing.T) {
	application, endpoints := newPublishingTestApplication(t)
	now := time.Unix(1700000000, 0).UTC()
	application.now = func() time.Time {
		now = now.Add(5 * time.Second)
		return now
	}
	root := publishingFixtureRoot(t, "one")
	require.Equal(t, 0, application.run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	require.Equal(t, 0, application.run(context.Background(), publishArgs(root, endpoints, releaseOne)))
}

// TestPublishPrintsOnlyConfigurationIdentifiers pins the output contract of
// publish: the project identity and release id only, never configuration
// values such as the decrypted secret or any rendered document content.
func TestPublishPrintsOnlyConfigurationIdentifiers(t *testing.T) {
	application, endpoints := newPublishingTestApplication(t)
	root := publishingFixtureRoot(t, "one")
	require.Equal(t, 0, application.run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	require.Contains(t, outputString(t, application.stdout), releaseOne)
	require.Contains(t, outputString(t, application.stdout), "prod/china/acme/account")
	require.NotContains(t, outputString(t, application.stdout), "actual-secret")
	require.NotContains(t, outputString(t, application.stderr), "actual-secret")
	require.NotContains(t, outputString(t, application.stdout), "8081")
}

// TestUsageErrorsExitWithCodeTwo pins the exit code of usage failures: a
// missing command, an unknown command, a malformed release id, non-positive
// timeout, unpaired TLS/credentials and extra positional args all fail with
// exit code 2 without ever constructing an etcd client.
func TestUsageErrorsExitWithCodeTwo(t *testing.T) {
	application := newTestApplication(t)
	require.Equal(t, 2, application.run(context.Background(), nil))
	require.Equal(t, 2, application.run(context.Background(), []string{"explode"}))
	require.Equal(t, 2, application.run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "https://etcd.example:2379",
		"--release-id", "not-a-git-id",
	}))
	require.Equal(t, 2, application.run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--timeout", "0s",
	}))
	require.Equal(t, 2, application.run(context.Background(), []string{
		"render", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account",
	}))
	require.Equal(t, 2, application.run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "http://127.0.0.1:2379",
		"--cert", "/tmp/only-cert.pem", "--release-id", releaseOne,
	}))
	require.Equal(t, 2, application.run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "extra-positional",
	}))

	t.Setenv("ETCD_USERNAME", "only-user")
	t.Setenv("ETCD_PASSWORD", "")
	require.Equal(t, 2, application.run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "http://127.0.0.1:2379",
		"--release-id", releaseOne,
	}))
}
