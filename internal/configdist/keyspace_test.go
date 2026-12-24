package configdist

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const releaseOne = "1111111111111111111111111111111111111111"

func requireValue[T any](t *testing.T, value T, err error) T {
	t.Helper()
	require.NoError(t, err)
	return value
}

func TestRuntimeScopeBuildsReleaseKeys(t *testing.T) {
	scope := RuntimeScope{
		ProjectScope: ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"},
		Service:      "user", Color: "blue", Namespace: "application",
	}
	active, err := ActiveKey(scope.ProjectScope)
	require.Equal(t, "/tiles/config/v1/prod/china/acme/account/active", requireValue(t, active, err))
	manifest, err := ManifestKey(scope.ProjectScope, releaseOne)
	require.Equal(t, "/tiles/config/v1/prod/china/acme/account/releases/"+releaseOne+"/manifest", requireValue(t, manifest, err))
	config, err := ConfigKey(scope, releaseOne)
	require.Equal(t, "/tiles/config/v1/prod/china/acme/account/releases/"+releaseOne+"/user/blue/application", requireValue(t, config, err))
}

func TestRuntimeScopeDefaultsAndRejectsEmptySegments(t *testing.T) {
	scope := RuntimeScope{ProjectScope: ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"}, Service: "user"}
	normalized, err := scope.Normalize()
	require.NoError(t, err)
	require.Equal(t, "clear", normalized.Color)
	require.Equal(t, "application", normalized.Namespace)
	_, err = (RuntimeScope{}).Normalize()
	require.ErrorIs(t, err, ErrInvalidScope)
}

func TestReleaseKeysRejectShortOrUppercaseIDs(t *testing.T) {
	scope := ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"}
	for _, releaseID := range []string{"abc123", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		_, err := ManifestKey(scope, releaseID)
		require.ErrorIs(t, err, ErrInvalidRelease)
	}
}

func TestKeysAndNormalizeRejectMalformedScopeSegments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope ProjectScope
	}{
		{"project is dotdot", ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: ".."}},
		{"cluster contains slash", ProjectScope{Env: "prod", Cluster: "a/b", Company: "acme", Project: "account"}},
		{"company contains space", ProjectScope{Env: "prod", Cluster: "china", Company: "ac me", Project: "account"}},
		{"env starts with dash", ProjectScope{Env: "-prod", Cluster: "china", Company: "acme", Project: "account"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ActiveKey(tc.scope)
			require.ErrorIs(t, err, ErrInvalidScope)
			_, err = ManifestKey(tc.scope, releaseOne)
			require.ErrorIs(t, err, ErrInvalidScope)
			runtime := RuntimeScope{
				ProjectScope: tc.scope, Service: "user", Color: "blue", Namespace: "application",
			}
			_, err = runtime.Normalize()
			require.ErrorIs(t, err, ErrInvalidScope)
			_, err = ConfigKey(runtime, releaseOne)
			require.ErrorIs(t, err, ErrInvalidScope)
		})
	}
}

func TestNormalizeAndConfigKeyRejectMalformedRuntimeSegments(t *testing.T) {
	base := ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"}
	for _, tc := range []struct {
		name    string
		runtime RuntimeScope
	}{
		{"service is dotdot", RuntimeScope{ProjectScope: base, Service: "..", Color: "blue", Namespace: "application"}},
		{"color contains slash", RuntimeScope{ProjectScope: base, Service: "user", Color: "a/b", Namespace: "application"}},
		{"namespace contains space", RuntimeScope{ProjectScope: base, Service: "user", Color: "blue", Namespace: "app lication"}},
		{"service starts with dash", RuntimeScope{ProjectScope: base, Service: "-user", Color: "blue", Namespace: "application"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.runtime.Normalize()
			require.ErrorIs(t, err, ErrInvalidScope)
			_, err = ConfigKey(tc.runtime, releaseOne)
			require.ErrorIs(t, err, ErrInvalidScope)
		})
	}
}

func TestKeyConstructorsRejectMalformedReleaseIDs(t *testing.T) {
	base := ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"}
	for _, releaseID := range []string{
		"", "abc123", strings.Repeat("A", 40), strings.Repeat("1", 41), strings.Repeat("g", 64),
	} {
		_, err := ManifestKey(base, releaseID)
		require.ErrorIs(t, err, ErrInvalidRelease)
		_, err = ConfigKey(RuntimeScope{ProjectScope: base, Service: "user"}, releaseID)
		require.ErrorIs(t, err, ErrInvalidRelease)
	}
}
