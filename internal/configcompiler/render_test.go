package configcompiler

import (
	"strings"
	"testing"

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
)

func TestRenderRedactedYAMLNeverShowsSecretValues(t *testing.T) {
	effective := EffectiveConfig{
		Target: Target{Service: "user", Color: "clear", Namespace: "application"},
		Data: map[string]any{
			"database": map[string]any{"host": "mysql.internal", "password": "actual-secret"},
		},
		SensitivePaths: map[string]struct{}{`/database/password`: {}},
	}
	rendered, err := RenderRedactedYAML(effective)
	require.NoError(t, err)
	require.Contains(t, string(rendered), "host: mysql.internal")
	require.Contains(t, string(rendered), "password: <redacted>")
	require.NotContains(t, string(rendered), "actual-secret")
	require.Equal(t, "actual-secret", effective.Data["database"].(map[string]any)["password"])
}

func TestRenderRedactedYAMLErrorsOnUnusableSensitivePath(t *testing.T) {
	cases := []struct {
		name    string
		pointer string
		data    map[string]any
	}{
		{
			name:    "empty pointer",
			pointer: "",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
		{
			name:    "pointer without leading slash",
			pointer: "database/password",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
		{
			name:    "invalid escape",
			pointer: "/database/pass~2word",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
		{
			name:    "trailing tilde",
			pointer: "/database/password~",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
		{
			name:    "missing key",
			pointer: "/database/absent",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
		{
			name:    "crosses a slice",
			pointer: "/keys/0",
			data:    map[string]any{"keys": []any{"actual-secret"}},
		},
		{
			name:    "addresses an object instead of a leaf",
			pointer: "/database",
			data:    map[string]any{"database": map[string]any{"password": "actual-secret"}},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			effective := EffectiveConfig{
				Target:         Target{Service: "user", Color: "clear", Namespace: "application"},
				Data:           testCase.data,
				SensitivePaths: map[string]struct{}{testCase.pointer: {}},
			}
			_, err := RenderRedactedYAML(effective)
			require.ErrorIs(t, err, ErrRedaction)
			require.NotContains(t, err.Error(), "actual-secret")
			require.NotContains(t, err.Error(), "mysql.internal")
		})
	}
}

func TestRenderRedactedYAMLSortsKeysAndPreservesValues(t *testing.T) {
	effective := EffectiveConfig{
		Target: Target{Service: "user", Color: "clear", Namespace: "application"},
		Data: map[string]any{
			"zeta":   "last",
			"alpha":  map[string]any{"omega": "deep-secret", "beta": 2},
			"middle": map[string]any{"port": 8080, "ratio": 1.5, "enabled": true, "hosts": []any{"a", "b"}},
		},
		SensitivePaths: map[string]struct{}{"/alpha/omega": {}},
	}
	before, err := configdist.Encode(effective.Data)
	require.NoError(t, err)

	first, err := RenderRedactedYAML(effective)
	require.NoError(t, err)
	second, err := RenderRedactedYAML(effective)
	require.NoError(t, err)
	require.Equal(t, string(first), string(second))

	rendered := string(first)
	require.Less(t, strings.Index(rendered, "alpha:"), strings.Index(rendered, "middle:"))
	require.Less(t, strings.Index(rendered, "middle:"), strings.Index(rendered, "zeta:"))
	require.Less(t, strings.Index(rendered, "beta:"), strings.Index(rendered, "omega:"))
	require.Contains(t, rendered, "port: 8080")
	require.Contains(t, rendered, "ratio: 1.5")
	require.Contains(t, rendered, "enabled: true")
	require.NotContains(t, rendered, "deep-secret")

	after, err := configdist.Encode(effective.Data)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
}

func TestRenderRedactedYAMLUnescapesPointerTokens(t *testing.T) {
	effective := EffectiveConfig{
		Target: Target{Service: "user", Color: "clear", Namespace: "application"},
		Data: map[string]any{
			"secrets": map[string]any{
				"a/b":   "slash-secret",
				"c~d":   "tilde-secret",
				"plain": "visible",
			},
		},
		SensitivePaths: map[string]struct{}{`/secrets/a~1b`: {}, `/secrets/c~0d`: {}},
	}
	rendered, err := RenderRedactedYAML(effective)
	require.NoError(t, err)
	require.Contains(t, string(rendered), "plain: visible")
	require.NotContains(t, string(rendered), "slash-secret")
	require.NotContains(t, string(rendered), "tilde-secret")
	require.Equal(t, 2, strings.Count(string(rendered), "<redacted>"))
}

func TestRenderRedactedYAMLRedactsWholeSlice(t *testing.T) {
	effective := EffectiveConfig{
		Target: Target{Service: "user", Color: "clear", Namespace: "application"},
		Data: map[string]any{
			"credentials": map[string]any{"tokens": []any{"tok-1", "tok-2"}},
		},
		SensitivePaths: map[string]struct{}{"/credentials/tokens": {}},
	}
	rendered, err := RenderRedactedYAML(effective)
	require.NoError(t, err)
	require.Contains(t, string(rendered), "tokens: <redacted>")
	require.NotContains(t, string(rendered), "tok-1")
	require.NotContains(t, string(rendered), "tok-2")
	require.Equal(t, []any{"tok-1", "tok-2"}, effective.Data["credentials"].(map[string]any)["tokens"])
}
