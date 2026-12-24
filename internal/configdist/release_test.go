package configdist

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEncodeIsDeterministicAndChecksumMatches(t *testing.T) {
	left := map[string]any{"server": map[string]any{"port": float64(8081)}, "enabled": true}
	right := map[string]any{"enabled": true, "server": map[string]any{"port": float64(8081)}}
	leftJSON, err := Encode(left)
	require.NoError(t, err)
	rightJSON, err := Encode(right)
	require.NoError(t, err)
	require.Equal(t, leftJSON, rightJSON)
	require.Len(t, Checksum(leftJSON), 64)
}

func TestEncodeRejectsNilManifestPointer(t *testing.T) {
	_, err := Encode((*Manifest)(nil))
	require.ErrorIs(t, err, ErrInvalidPayload)
}

func TestDecodeObjectRejectsArrayRoot(t *testing.T) {
	_, err := DecodeObject([]byte(`["not", "an", "object"]`))
	require.ErrorIs(t, err, ErrInvalidPayload)
}

func TestDecodeObjectRejectsTrailingTokens(t *testing.T) {
	for _, payload := range []string{`{"a":1} ]`, `{"a":1} }`, `{"a":1} {"b":2}`, `{"a":1} null`} {
		_, err := DecodeObject([]byte(payload))
		require.ErrorIs(t, err, ErrInvalidPayload)
	}
	value, err := DecodeObject([]byte("{\"a\":1}\n"))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"a": float64(1)}, value)
}

func TestManifestValidateRejectsMismatchedOrUnsortedEntries(t *testing.T) {
	manifest := Manifest{
		SchemaVersion: 1,
		ReleaseID:     releaseOne,
		SourceCommit:  releaseOne,
		Scope:         ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"},
		CreatedAt:     time.Unix(100, 0).UTC(),
		Entries: []ManifestEntry{
			{Service: "user", Color: "clear", Namespace: "logging", SHA256: strings.Repeat("a", 64), Size: 2},
			{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("b", 64), Size: 2},
		},
	}
	require.ErrorIs(t, manifest.Validate(), ErrInvalidPayload)
	manifest.Entries[0], manifest.Entries[1] = manifest.Entries[1], manifest.Entries[0]
	require.NoError(t, manifest.Validate())

	manifest.SourceCommit = strings.Repeat("2", 40)
	require.ErrorIs(t, manifest.Validate(), ErrInvalidPayload)

	manifest.SourceCommit = releaseOne
	manifest.Entries = nil
	require.ErrorIs(t, manifest.Validate(), ErrInvalidPayload)

	manifest.Entries = []ManifestEntry{
		{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("b", 64), Size: 0},
	}
	require.ErrorIs(t, manifest.Validate(), ErrInvalidPayload)
}

func TestManifestEqualContentIgnoresCreatedAt(t *testing.T) {
	base := Manifest{
		SchemaVersion: 1,
		ReleaseID:     releaseOne,
		SourceCommit:  releaseOne,
		Scope:         ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"},
		CreatedAt:     time.Unix(100, 0).UTC(),
		Entries: []ManifestEntry{
			{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("a", 64), Size: 2},
		},
	}
	later := base
	later.CreatedAt = time.Unix(200, 0).UTC()
	require.True(t, base.EqualContent(later))

	different := later
	different.Entries = []ManifestEntry{
		{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("b", 64), Size: 2},
	}
	require.False(t, base.EqualContent(different))
}
