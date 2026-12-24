package configdist

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"time"
)

// ErrInvalidPayload reports a payload or manifest document that violates the
// release protocol.
var ErrInvalidPayload = errors.New("invalid configuration payload")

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

// Encode serializes value to deterministic JSON. Manifest entries are copied
// and sorted by service, color and namespace first; checksum and size only
// break ties between duplicate entries so the order is always total.
// encoding/json already sorts map keys, so object key order never varies.
// A nil *Manifest is rejected instead of encoding as "null".
func Encode(value any) ([]byte, error) {
	switch typed := value.(type) {
	case Manifest:
		typed.Entries = sortedEntries(typed.Entries)
		value = typed
	case *Manifest:
		if typed == nil {
			return nil, fmt.Errorf("%w: manifest pointer is nil", ErrInvalidPayload)
		}
		sorted := *typed
		sorted.Entries = sortedEntries(typed.Entries)
		value = &sorted
	}
	return json.Marshal(value)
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

// DecodeObject decodes a JSON configuration document. It rejects payloads that
// are not a single JSON object, including trailing tokens.
func DecodeObject(payload []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, fmt.Errorf("%w: payload is not a JSON object", ErrInvalidPayload)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%w: payload has trailing data", ErrInvalidPayload)
	}
	return value, nil
}

// Checksum returns the lowercase hex SHA-256 of payload.
func Checksum(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// Validate reports whether the manifest satisfies the release protocol.
func (m Manifest) Validate() error {
	if m.SchemaVersion < 1 {
		return fmt.Errorf("%w: schema version %d is not positive", ErrInvalidPayload, m.SchemaVersion)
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
		if err := validateScopeSegment("entry service", entry.Service); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidPayload, index, err)
		}
		if err := validateScopeSegment("entry color", entry.Color); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidPayload, index, err)
		}
		if err := validateScopeSegment("entry namespace", entry.Namespace); err != nil {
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
