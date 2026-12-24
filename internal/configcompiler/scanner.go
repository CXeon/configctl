package configcompiler

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/CXeon/configctl/internal/configdist"
)

// segmentPattern is the single accepted shape for service, color and
// namespace path segments. It also rejects "." and ".." because the first
// character must be alphanumeric.
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

const (
	secretSuffix = ".secrets.sops.yaml"
	plainSuffix  = ".yaml"
	schemaSuffix = ".schema.json"
)

// Scan walks the project root and returns its declaration model. Every level
// rejects symbolic links; only directories named _project or a valid service,
// color directories, and recognized configuration file names are accepted.
// Names are parsed as secrets first (namespace.secrets.sops.yaml), then as
// plain YAML; .schema.json helpers are accepted only inside a service's clear
// directory. Each service must declare a plain clear/application.yaml.
func Scan(root string, scope configdist.ProjectScope) (*SourceProject, error) {
	if err := scope.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSourceTree, err)
	}
	project := &SourceProject{
		Root:         root,
		Scope:        scope,
		ProjectClear: make(map[string]SourceLayer),
		Services:     make(map[string]SourceService),
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read project root: %w", ErrInvalidSourceTree, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if isSymlink(entry) {
			return nil, rejectSymlink(name)
		}
		if !entry.IsDir() {
			return nil, fmt.Errorf("%w: unexpected file %q in project root", ErrInvalidSourceTree, name)
		}
		if name == projectDirName {
			if err := scanProjectDir(filepath.Join(root, name), project.ProjectClear); err != nil {
				return nil, err
			}
			continue
		}
		if !segmentPattern.MatchString(name) {
			return nil, fmt.Errorf("%w: invalid service directory name %q", ErrInvalidSourceTree, name)
		}
		if err := scanServiceDir(name, filepath.Join(root, name), project.Services); err != nil {
			return nil, err
		}
	}
	if len(project.Services) == 0 {
		return nil, fmt.Errorf("%w: project declares no services", ErrInvalidSourceTree)
	}
	for _, name := range sortedServiceNames(project.Services) {
		clear := project.Services[name].Colors[defaultColorName]
		if clear[defaultNamespaceName].PlainPath == "" {
			return nil, fmt.Errorf("%w: service %q is missing plain %s",
				ErrInvalidSourceTree, name, filepath.Join(name, defaultColorName, defaultNamespaceName+plainSuffix))
		}
	}
	return project, nil
}

// scanProjectDir reads _project, which may contain only its clear directory.
func scanProjectDir(dir string, layers map[string]SourceLayer) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: cannot read %s: %w", ErrInvalidSourceTree, projectDirName, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		rel := filepath.Join(projectDirName, name)
		if isSymlink(entry) {
			return rejectSymlink(rel)
		}
		if !entry.IsDir() {
			return fmt.Errorf("%w: unexpected file %q under %s", ErrInvalidSourceTree, name, projectDirName)
		}
		if name != defaultColorName {
			return fmt.Errorf("%w: only the %q color is supported for %s, found %q",
				ErrInvalidSourceTree, defaultColorName, projectDirName, rel)
		}
		if err := scanLayerDir(filepath.Join(dir, name), rel, layers, nil); err != nil {
			return err
		}
	}
	return nil
}

// scanServiceDir reads one service directory, which may contain only color
// directories. Schema helpers are collected only for the clear color.
func scanServiceDir(service, dir string, services map[string]SourceService) error {
	declared := SourceService{
		Colors:  make(map[string]map[string]SourceLayer),
		Schemas: make(map[string]string),
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: cannot read service %q: %w", ErrInvalidSourceTree, service, err)
	}
	for _, entry := range entries {
		color := entry.Name()
		rel := filepath.Join(service, color)
		if isSymlink(entry) {
			return rejectSymlink(rel)
		}
		if !entry.IsDir() {
			return fmt.Errorf("%w: unexpected file %q in service directory %q", ErrInvalidSourceTree, rel, service)
		}
		if !segmentPattern.MatchString(color) {
			return fmt.Errorf("%w: invalid color directory name %q", ErrInvalidSourceTree, rel)
		}
		layers := make(map[string]SourceLayer)
		var schemas map[string]string
		if color == defaultColorName {
			schemas = declared.Schemas
		}
		if err := scanLayerDir(filepath.Join(dir, color), rel, layers, schemas); err != nil {
			return err
		}
		declared.Colors[color] = layers
	}
	services[service] = declared
	return nil
}

// scanLayerDir reads one configuration directory (a _project/clear or service
// color directory) into layers. When schemas is non-nil the directory is a
// service clear directory and namespace.schema.json helpers are accepted;
// otherwise they are unrecognized files.
func scanLayerDir(dir, rel string, layers map[string]SourceLayer, schemas map[string]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: cannot read %q: %w", ErrInvalidSourceTree, rel, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		relFile := filepath.Join(rel, name)
		if isSymlink(entry) {
			return rejectSymlink(relFile)
		}
		if entry.IsDir() {
			return fmt.Errorf("%w: unexpected directory %q under %q", ErrInvalidSourceTree, name, rel)
		}
		switch {
		case strings.HasSuffix(name, secretSuffix):
			namespace := strings.TrimSuffix(name, secretSuffix)
			if !segmentPattern.MatchString(namespace) {
				return fmt.Errorf("%w: secret file %q has no valid namespace name", ErrInvalidSourceTree, relFile)
			}
			layer := layers[namespace]
			layer.SecretPath = filepath.Join(dir, name)
			layers[namespace] = layer
		case strings.HasSuffix(name, plainSuffix):
			namespace := strings.TrimSuffix(name, plainSuffix)
			if !segmentPattern.MatchString(namespace) {
				return fmt.Errorf("%w: configuration file %q has no valid namespace name", ErrInvalidSourceTree, relFile)
			}
			layer := layers[namespace]
			layer.PlainPath = filepath.Join(dir, name)
			layers[namespace] = layer
		case schemas != nil && strings.HasSuffix(name, schemaSuffix):
			namespace := strings.TrimSuffix(name, schemaSuffix)
			if !segmentPattern.MatchString(namespace) {
				return fmt.Errorf("%w: schema file %q has no valid namespace name", ErrInvalidSourceTree, relFile)
			}
			schemas[namespace] = filepath.Join(dir, name)
		default:
			return fmt.Errorf("%w: unrecognized file %q", ErrInvalidSourceTree, relFile)
		}
	}
	return nil
}

func isSymlink(entry os.DirEntry) bool {
	return entry.Type()&fs.ModeSymlink != 0
}

func rejectSymlink(rel string) error {
	return fmt.Errorf("%w: %q must not be a symbolic link", ErrInvalidSourceTree, rel)
}

func sortedServiceNames(services map[string]SourceService) []string {
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
