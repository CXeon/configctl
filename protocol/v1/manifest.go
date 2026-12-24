package v1

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"time"
)

var checksumPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Manifest describes one immutable project release.
type Manifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	ReleaseID     string          `json:"releaseId"`
	SourceCommit  string          `json:"sourceCommit"`
	Scope         ProjectScope    `json:"scope"`
	CreatedAt     time.Time       `json:"createdAt"`
	Entries       []ManifestEntry `json:"entries"`
}

// ManifestEntry describes one configuration file within a release.
type ManifestEntry struct {
	Service   string `json:"service"`
	Color     string `json:"color"`
	Namespace string `json:"namespace"`
	SHA256    string `json:"sha256"`
	Size      int    `json:"size"`
}

// Validate reports whether the manifest satisfies the v1 release protocol.
func (m Manifest) Validate() error {
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: schema version %d is not supported (want %d)", ErrInvalidPayload, m.SchemaVersion, SchemaVersion)
	}
	if err := ValidateReleaseID(m.ReleaseID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, err)
	}
	if m.SourceCommit != m.ReleaseID {
		return fmt.Errorf("%w: source commit does not match release id", ErrInvalidPayload)
	}
	if err := m.Scope.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, err)
	}
	if len(m.Entries) == 0 {
		return fmt.Errorf("%w: manifest has no entries", ErrInvalidPayload)
	}

	seen := make(map[string]struct{}, len(m.Entries))
	for index, entry := range m.Entries {
		if err := ValidateSegment("entry service", entry.Service); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidPayload, index, err)
		}
		if err := ValidateSegment("entry color", entry.Color); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidPayload, index, err)
		}
		if err := ValidateSegment("entry namespace", entry.Namespace); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidPayload, index, err)
		}
		if !checksumPattern.MatchString(entry.SHA256) {
			return fmt.Errorf("%w: entry %d has an invalid checksum", ErrInvalidPayload, index)
		}
		if entry.Size <= 0 {
			return fmt.Errorf("%w: entry %d has non-positive size", ErrInvalidPayload, index)
		}
		identity := entry.Service + "\x00" + entry.Color + "\x00" + entry.Namespace
		if _, duplicate := seen[identity]; duplicate {
			return fmt.Errorf("%w: duplicate entry for service %q color %q namespace %q",
				ErrInvalidPayload, entry.Service, entry.Color, entry.Namespace)
		}
		seen[identity] = struct{}{}
		if index > 0 && compareEntries(m.Entries[index-1], entry) >= 0 {
			return fmt.Errorf("%w: entries are not sorted by service, color, namespace", ErrInvalidPayload)
		}
	}
	return nil
}

// EqualContent reports whether two manifests describe the exact same release
// content (schema version, release id, source commit, project scope and sorted
// entries), ignoring CreatedAt so retrying an identical publish with a new wall
// clock timestamp remains idempotent.
func (m Manifest) EqualContent(other Manifest) bool {
	return m.SchemaVersion == other.SchemaVersion &&
		m.ReleaseID == other.ReleaseID &&
		m.SourceCommit == other.SourceCommit &&
		m.Scope == other.Scope &&
		slices.Equal(m.Entries, other.Entries)
}

// DecodeManifest decodes and validates a single JSON object manifest payload.
func DecodeManifest(payload []byte) (Manifest, error) {
	if _, err := DecodeObject(payload); err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(payload, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: decode manifest: %v", ErrInvalidPayload, err)
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func sortedEntries(entries []ManifestEntry) []ManifestEntry {
	sorted := make([]ManifestEntry, len(entries))
	copy(sorted, entries)
	slices.SortFunc(sorted, compareEntries)
	return sorted
}

func compareEntries(left, right ManifestEntry) int {
	if order := cmp.Compare(left.Service, right.Service); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Color, right.Color); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Namespace, right.Namespace); order != 0 {
		return order
	}
	if order := cmp.Compare(left.SHA256, right.SHA256); order != 0 {
		return order
	}
	return cmp.Compare(left.Size, right.Size)
}
