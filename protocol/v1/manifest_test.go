package v1

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestManifestValidateAndDecode(t *testing.T) {
	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		ReleaseID:     releaseOne,
		SourceCommit:  releaseOne,
		Scope:         ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"},
		CreatedAt:     time.Unix(100, 0).UTC(),
		Entries: []ManifestEntry{
			{Service: "user", Color: "clear", Namespace: "logging", SHA256: strings.Repeat("a", 64), Size: 2},
			{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("b", 64), Size: 2},
		},
	}
	// Unsorted entries fail validation.
	require.ErrorIs(t, manifest.Validate(), ErrInvalidPayload)

	manifest.Entries[0], manifest.Entries[1] = manifest.Entries[1], manifest.Entries[0]
	require.NoError(t, manifest.Validate())

	raw, err := Encode(manifest)
	require.NoError(t, err)
	decoded, err := DecodeManifest(raw)
	require.NoError(t, err)
	require.True(t, manifest.EqualContent(decoded))

	// Unsupported schema version.
	badVersion := manifest
	badVersion.SchemaVersion = SchemaVersion + 1
	require.ErrorIs(t, badVersion.Validate(), ErrInvalidPayload)

	// Mismatched source commit.
	badCommit := manifest
	badCommit.SourceCommit = strings.Repeat("2", 40)
	require.ErrorIs(t, badCommit.Validate(), ErrInvalidPayload)

	// Empty entries.
	emptyEntries := manifest
	emptyEntries.Entries = nil
	require.ErrorIs(t, emptyEntries.Validate(), ErrInvalidPayload)

	// Non-positive entry size.
	zeroSize := manifest
	zeroSize.Entries = []ManifestEntry{
		{Service: "user", Color: "clear", Namespace: "application", SHA256: strings.Repeat("b", 64), Size: 0},
	}
	require.ErrorIs(t, zeroSize.Validate(), ErrInvalidPayload)
}

func TestManifestEqualContentIgnoresCreatedAt(t *testing.T) {
	base := Manifest{
		SchemaVersion: SchemaVersion,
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
