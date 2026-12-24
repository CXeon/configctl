package cli

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func TestHelpListsAllSubcommands(t *testing.T) {
	app := newTestApp(t)
	exitCode := app.Run(context.Background(), []string{"help"})
	require.Equal(t, ExitSuccess, exitCode)
	for _, name := range []string{"validate", "render", "publish", "rollback"} {
		require.Contains(t, outputString(t, app.Stdout), name)
	}
}

func TestHTTPSEndpointPolicy(t *testing.T) {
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
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := HTTPSEndpoint(tc.endpoint)
			if tc.accepted {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestValidateDoesNotConstructEtcdClient(t *testing.T) {
	app := newTestApp(t)
	app.NewEtcdClient = func(EtcdOptions) (*clientv3.Client, error) {
		t.Fatal("validate must not connect to etcd")
		return nil, nil
	}
	exitCode := app.Run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
	})
	require.Equal(t, ExitSuccess, exitCode)
}

func TestValidateRejectsInvalidScopeAndEmptyProject(t *testing.T) {
	t.Run("malformed scope returns usage error", func(t *testing.T) {
		app := newTestApp(t)
		exitCode := app.Run(context.Background(), []string{
			"validate", "--root", fixtureRoot(t), "--env", "../bad", "--cluster", "china", "--company", "acme", "--project", "account",
		})
		require.Equal(t, ExitUsage, exitCode)
	})
	t.Run("project with no services fails validation", func(t *testing.T) {
		app := newTestApp(t)
		emptyProject := writeSourceTree(t, map[string]string{
			"_project/clear/application.yaml": "log:\n  level: info\n",
		})
		exitCode := app.Run(context.Background(), []string{
			"validate", "--root", emptyProject, "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
		})
		require.Equal(t, ExitFailure, exitCode)
	})
}

func TestRenderPrintsOnlyRedactedConfiguration(t *testing.T) {
	app := newTestApp(t)
	exitCode := app.Run(context.Background(), []string{
		"render", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china", "--company", "acme", "--project", "account",
		"--service", "user", "--color", "blue", "--namespace", "application",
	})
	require.Equal(t, ExitSuccess, exitCode)
	require.Contains(t, outputString(t, app.Stdout), "<redacted>")
	require.NotContains(t, outputString(t, app.Stdout), "actual-secret")
	require.NotContains(t, outputString(t, app.Stderr), "actual-secret")
}

func TestPublishThenRollbackUpdatesActiveAndReleasePayloads(t *testing.T) {
	app, endpoints := newPublishingTestApp(t)
	raw := newRawEtcdClient(t, endpoints)
	root := publishingFixtureRoot(t, "one")

	require.Equal(t, ExitSuccess, app.Run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	activeRelease, data := readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseOne, activeRelease)
	require.Equal(t, "one", data["version"])

	writePublishedVersion(t, root, "two")
	require.Equal(t, ExitSuccess, app.Run(context.Background(), publishArgs(root, endpoints, releaseTwo)))
	activeRelease, data = readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseTwo, activeRelease)
	require.Equal(t, "two", data["version"])

	require.Equal(t, ExitSuccess, app.Run(context.Background(), rollbackArgs(endpoints, releaseOne)))
	activeRelease, data = readActiveEffectiveConfig(t, raw, "user", "blue", "application")
	require.Equal(t, releaseOne, activeRelease)
	require.Equal(t, "one", data["version"])
}

func TestPublishRetryWithAdvancingClockIsIdempotent(t *testing.T) {
	app, endpoints := newPublishingTestApp(t)
	now := time.Unix(1700000000, 0).UTC()
	app.Now = func() time.Time {
		now = now.Add(5 * time.Second)
		return now
	}
	root := publishingFixtureRoot(t, "one")
	require.Equal(t, ExitSuccess, app.Run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	require.Equal(t, ExitSuccess, app.Run(context.Background(), publishArgs(root, endpoints, releaseOne)))
}

func TestPublishPrintsOnlyConfigurationIdentifiers(t *testing.T) {
	app, endpoints := newPublishingTestApp(t)
	root := publishingFixtureRoot(t, "one")
	require.Equal(t, ExitSuccess, app.Run(context.Background(), publishArgs(root, endpoints, releaseOne)))
	require.Contains(t, outputString(t, app.Stdout), releaseOne)
	require.Contains(t, outputString(t, app.Stdout), "prod/china/acme/account")
	require.NotContains(t, outputString(t, app.Stdout), "actual-secret")
	require.NotContains(t, outputString(t, app.Stderr), "actual-secret")
	require.NotContains(t, outputString(t, app.Stdout), "8081")
}

func TestUsageErrorsExitWithCodeTwo(t *testing.T) {
	app := newTestApp(t)
	require.Equal(t, ExitUsage, app.Run(context.Background(), nil))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{"explode"}))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "https://etcd.example:2379",
		"--release-id", "not-a-git-id",
	}))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--timeout", "0s",
	}))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"render", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account",
	}))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "http://127.0.0.1:2379",
		"--cert", "/tmp/only-cert.pem", "--release-id", releaseOne,
	}))
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"validate", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "extra-positional",
	}))

	t.Setenv("ETCD_USERNAME", "only-user")
	t.Setenv("ETCD_PASSWORD", "")
	require.Equal(t, ExitUsage, app.Run(context.Background(), []string{
		"publish", "--root", fixtureRoot(t), "--env", "prod", "--cluster", "china",
		"--company", "acme", "--project", "account", "--endpoints", "http://127.0.0.1:2379",
		"--release-id", releaseOne,
	}))
}
