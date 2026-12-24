package v1

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	// ProtocolVersion identifies this wire protocol major version.
	ProtocolVersion = "v1"
	// SchemaVersion is the manifest schemaVersion value defined by protocol v1.
	SchemaVersion = 1
	// RootPrefix is the fixed etcd key prefix for all v1 distribution data.
	RootPrefix = "/configctl/v1"

	// DefaultColor is the default color dimension when omitted by a client.
	DefaultColor = "clear"
	// DefaultNamespace is the default namespace dimension when omitted by a client.
	DefaultNamespace = "application"

	// MaxPayloadBytes is the maximum allowed size in bytes for a single
	// compiled configuration payload or manifest. It stays safely below etcd's
	// default 1.5 MiB (1,572,864 byte) request limit, leaving headroom for key
	// and transaction framing.
	MaxPayloadBytes = 1_500_000

	activeSegment   = "active"
	manifestSegment = "manifest"
	releasesSegment = "releases"
)

var (
	// ErrInvalidScope reports a scope with empty or malformed dimensions.
	ErrInvalidScope = errors.New("invalid configuration scope")
	// ErrInvalidRelease reports a release id that is not a lowercase git object id.
	ErrInvalidRelease = errors.New("invalid configuration release")

	// scopeSegmentPattern also rejects the special path segments "." and ".."
	// because the first character must be alphanumeric.
	scopeSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	releaseIDPattern    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// ProjectScope identifies one project's configuration subtree in the keyspace.
type ProjectScope struct {
	Env     string `json:"env"`
	Cluster string `json:"cluster"`
	Company string `json:"company"`
	Project string `json:"project"`
}

// RuntimeScope identifies one service configuration file within a project release.
type RuntimeScope struct {
	ProjectScope
	Service   string `json:"service"`
	Color     string `json:"color"`
	Namespace string `json:"namespace"`
}

// ValidateSegment verifies that value is a non-empty scope segment matching
// [A-Za-z0-9][A-Za-z0-9._-]*.
func ValidateSegment(kind, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s is empty", ErrInvalidScope, kind)
	}
	if !scopeSegmentPattern.MatchString(value) {
		return fmt.Errorf("%w: %s %q has illegal characters", ErrInvalidScope, kind, value)
	}
	return nil
}

// Validate verifies that every dimension of the project scope is non-empty and
// matches the accepted segment pattern.
func (s ProjectScope) Validate() error {
	for _, segment := range []struct{ kind, value string }{
		{"env", s.Env},
		{"cluster", s.Cluster},
		{"company", s.Company},
		{"project", s.Project},
	} {
		if err := ValidateSegment(segment.kind, segment.value); err != nil {
			return err
		}
	}
	return nil
}

// Normalize fills the default color and namespace and validates every dimension.
func (s RuntimeScope) Normalize() (RuntimeScope, error) {
	if s.Color == "" {
		s.Color = DefaultColor
	}
	if s.Namespace == "" {
		s.Namespace = DefaultNamespace
	}
	if err := s.ProjectScope.Validate(); err != nil {
		return RuntimeScope{}, err
	}
	for _, segment := range []struct{ kind, value string }{
		{"service", s.Service},
		{"color", s.Color},
		{"namespace", s.Namespace},
	} {
		if err := ValidateSegment(segment.kind, segment.value); err != nil {
			return RuntimeScope{}, err
		}
	}
	return s, nil
}

// ValidateReleaseID verifies that releaseID is a lowercase git object id
// (40 hex characters for SHA-1 or 64 for SHA-256).
func ValidateReleaseID(releaseID string) error {
	if !releaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("%w: release id is not a lowercase git object id", ErrInvalidRelease)
	}
	return nil
}

// joinKey escapes every dimension independently so unescaped input never
// reaches the key builder.
func joinKey(segments ...string) string {
	escaped := make([]string, len(segments))
	for i, segment := range segments {
		escaped[i] = url.PathEscape(segment)
	}
	return RootPrefix + "/" + strings.Join(escaped, "/")
}

// ActiveKey returns the key holding the project's currently active release id.
func ActiveKey(scope ProjectScope) (string, error) {
	if err := scope.Validate(); err != nil {
		return "", err
	}
	return joinKey(scope.Env, scope.Cluster, scope.Company, scope.Project, activeSegment), nil
}

// ManifestKey returns the key holding a release's manifest document.
func ManifestKey(scope ProjectScope, releaseID string) (string, error) {
	if err := scope.Validate(); err != nil {
		return "", err
	}
	if err := ValidateReleaseID(releaseID); err != nil {
		return "", err
	}
	return joinKey(scope.Env, scope.Cluster, scope.Company, scope.Project, releasesSegment, releaseID, manifestSegment), nil
}

// ConfigKey returns the key holding one service configuration file of a release.
func ConfigKey(scope RuntimeScope, releaseID string) (string, error) {
	normalized, err := scope.Normalize()
	if err != nil {
		return "", err
	}
	if err := ValidateReleaseID(releaseID); err != nil {
		return "", err
	}
	return joinKey(
		normalized.Env,
		normalized.Cluster,
		normalized.Company,
		normalized.Project,
		releasesSegment,
		releaseID,
		normalized.Service,
		normalized.Color,
		normalized.Namespace,
	), nil
}
