// Package configcompiler compiles the centralized Git configuration
// repository into the effective configuration releases published to etcd.
// The directory layout itself declares services, colors and namespaces;
// no separate project manifest exists.
package configcompiler

import (
	"cmp"
	"errors"
	"slices"

	"github.com/CXeon/configctl/internal/configdist"
)

// ErrInvalidSourceTree reports a configuration source tree that violates the
// directory-declaration protocol: unrecognized files or directories, illegal
// name formats, symbolic links, or missing required declarations.
var ErrInvalidSourceTree = errors.New("invalid configuration source tree")

const (
	// projectDirName is the reserved top-level directory holding project-wide
	// clear configuration; it is not a valid service name.
	projectDirName = "_project"
	// defaultColorName is the only color allowed for _project and the color
	// every service must declare.
	defaultColorName = "clear"
	// defaultNamespaceName names the namespace every service must provide as
	// a plain clear layer.
	defaultNamespaceName = "application"
)

// Target identifies one effective configuration unit: the configuration of
// one namespace as merged for one service and one color.
type Target struct {
	Service   string
	Color     string
	Namespace string
}

// SourceLayer points at the plain and SOPS-encrypted fragments of one
// namespace within one directory layer. An empty path means the fragment is
// absent; scanning never reads or decrypts fragment contents.
type SourceLayer struct {
	PlainPath  string
	SecretPath string
}

// SourceService declares one service. Colors maps color to its namespace
// layers; Schemas maps namespace to the optional JSON schema helper found in
// the service's clear directory.
type SourceService struct {
	Colors  map[string]map[string]SourceLayer
	Schemas map[string]string
}

// SourceProject is the scanned declaration of one project's source tree.
// ProjectClear holds the layers of _project/clear; Services holds every
// declared service keyed by service name.
type SourceProject struct {
	Root         string
	Scope        configdist.ProjectScope
	ProjectClear map[string]SourceLayer
	Services     map[string]SourceService
}

// Targets returns every target declared by the tree: for each service color,
// the union of the namespaces declared by _project/clear, the service's clear
// layer and that color's layer. Targets are sorted by service, color and
// namespace.
func (p *SourceProject) Targets() []Target {
	targets := make([]Target, 0)
	for service, declared := range p.Services {
		for color, colorLayers := range declared.Colors {
			namespaces := make(map[string]struct{}, len(p.ProjectClear)+len(colorLayers))
			for namespace := range p.ProjectClear {
				namespaces[namespace] = struct{}{}
			}
			for namespace := range declared.Colors[defaultColorName] {
				namespaces[namespace] = struct{}{}
			}
			for namespace := range colorLayers {
				namespaces[namespace] = struct{}{}
			}
			for namespace := range namespaces {
				targets = append(targets, Target{Service: service, Color: color, Namespace: namespace})
			}
		}
	}
	slices.SortFunc(targets, compareTargets)
	return targets
}

// Layers returns the source layers contributing to target in merge order:
// project clear, service clear, then the service color layer. Absent layers
// are skipped, and the service clear layer is not repeated when the target
// color is clear.
func (p *SourceProject) Layers(target Target) []SourceLayer {
	layers := make([]SourceLayer, 0, 3)
	if layer, ok := p.ProjectClear[target.Namespace]; ok {
		layers = append(layers, layer)
	}
	service, ok := p.Services[target.Service]
	if !ok {
		return layers
	}
	if layer, ok := service.Colors[defaultColorName][target.Namespace]; ok {
		layers = append(layers, layer)
	}
	if target.Color != defaultColorName {
		if layer, ok := service.Colors[target.Color][target.Namespace]; ok {
			layers = append(layers, layer)
		}
	}
	return layers
}

func compareTargets(left, right Target) int {
	if order := cmp.Compare(left.Service, right.Service); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Color, right.Color); order != 0 {
		return order
	}
	return cmp.Compare(left.Namespace, right.Namespace)
}
