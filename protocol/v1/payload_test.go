package v1

import (
	"testing"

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
