package compiler

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ErrSchemaValidation reports an effective configuration that fails the
// optional schema helper declared for its service and namespace, or a schema
// helper that cannot be compiled under the offline, project-local reference
// rules. Error text carries only target, schema and instance locations plus
// the failing keyword; the library diagnostics may embed instance values and
// are never wrapped or echoed.
var ErrSchemaValidation = errors.New("configuration schema validation failed")

// ValidateSchemas checks every compiled effective configuration against the
// optional schema helper declared for its service and namespace
// (service/clear/<namespace>.schema.json). One schema applies to every color
// of that service and namespace; targets without a schema pass, targets with
// one must satisfy it. Compilation and validation are offline and
// deterministic: standard $schema dialect identifiers resolve from the
// library's embedded meta-schemas, while every other referenced resource must
// be a file inside the project root after resolving symbolic links — a $ref
// pointing at an HTTP/HTTPS address or outside the project root is rejected.
func ValidateSchemas(source *SourceProject, compiled *CompiledProject) error {
	if source == nil {
		return errors.New("compiler: source project is nil")
	}
	if compiled == nil {
		return errors.New("compiler: compiled project is nil")
	}
	absRoot, err := filepath.Abs(source.Root)
	if err != nil {
		return fmt.Errorf("%w: cannot resolve project root: %w", ErrSchemaValidation, err)
	}
	root, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("%w: cannot resolve project root: %w", ErrSchemaValidation, err)
	}
	loader := projectSchemaLoader{root: root}
	schemas := make(map[string]*jsonschema.Schema)
	for _, config := range compiled.Configs {
		service, ok := source.Services[config.Target.Service]
		if !ok {
			continue
		}
		path, ok := service.Schemas[config.Target.Namespace]
		if !ok || path == "" {
			continue
		}
		absPath, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("%w: target %q: cannot resolve schema path: %w", ErrSchemaValidation, targetLocation(config.Target), err)
		}
		schema, ok := schemas[absPath]
		if !ok {
			schema, err = compileSchema(absRoot, loader, absPath)
			if err != nil {
				return fmt.Errorf("%w: target %q: %w", ErrSchemaValidation, targetLocation(config.Target), err)
			}
			schemas[absPath] = schema
		}
		if err := schema.Validate(config.Data); err != nil {
			return fmt.Errorf("%w: target %q: schema %q: %s",
				ErrSchemaValidation, targetLocation(config.Target), relativeTo(absRoot, absPath),
				describeValidationFailures(err))
		}
	}
	return nil
}

// compileSchema compiles one schema helper with loading confined to the
// project root. Compile failures are reduced to the schema location and,
// when the library rejected a reference, the loader's own sanitized reason;
// other library diagnostics may quote schema content and are dropped.
func compileSchema(root string, loader projectSchemaLoader, path string) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(loader)
	schema, err := compiler.Compile(fileURL(path))
	if err != nil {
		var loadErr *jsonschema.LoadURLError
		if errors.As(err, &loadErr) {
			return nil, fmt.Errorf("cannot compile schema %q: %s", relativeTo(root, path), loadErr.Err)
		}
		return nil, fmt.Errorf("cannot compile schema %q: invalid schema document", relativeTo(root, path))
	}
	return schema, nil
}

// projectSchemaLoader loads schema resources for one project root. It
// rejects every non-file URL, so a $ref pointing at an HTTP/HTTPS address can
// never leave the machine, and confines file URLs to the project root after
// resolving symbolic links. Its error text never includes document content.
type projectSchemaLoader struct {
	root string
}

// Load implements jsonschema.URLLoader. Standard $schema dialect identifiers
// never reach the loader because the library resolves them from its embedded
// meta-schemas.
func (l projectSchemaLoader) Load(rawURL string) (any, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("schema reference %q is not a valid URL", rawURL)
	}
	if parsed.Scheme != "file" {
		return nil, fmt.Errorf("schema reference %q is not a local file: only references inside the project are allowed", rawURL)
	}
	if parsed.Host != "" {
		return nil, fmt.Errorf("schema reference %q must not specify a remote host", rawURL)
	}
	localPath := pathFromFileURL(parsed.Path)
	resolved, err := filepath.EvalSymlinks(localPath)
	if err != nil {
		return nil, fmt.Errorf("schema reference %q cannot be resolved", rawURL)
	}
	if rel, err := filepath.Rel(l.root, resolved); err != nil ||
		rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("schema reference %q escapes the project root", rawURL)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("schema file for reference %q cannot be read", rawURL)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("schema file for reference %q is not valid JSON", rawURL)
	}
	return document, nil
}

// describeValidationFailures reduces a validation error to one clause per
// leaf failure naming the instance location and the failing keyword. The
// library's localized messages may embed instance values and are never used.
func describeValidationFailures(err error) string {
	var validationErr *jsonschema.ValidationError
	if !errors.As(err, &validationErr) {
		return "configuration does not match schema"
	}
	failures := make([]string, 0, 1)
	collectValidationFailures(validationErr, &failures)
	if len(failures) == 0 {
		failures = append(failures, `instance "" violates keyword "schema"`)
	}
	return strings.Join(failures, "; ")
}

func collectValidationFailures(err *jsonschema.ValidationError, failures *[]string) {
	if len(err.Causes) == 0 {
		*failures = append(*failures, fmt.Sprintf("instance %q violates keyword %q",
			instancePointer(err.InstanceLocation), failingKeyword(err.ErrorKind)))
		return
	}
	for _, cause := range err.Causes {
		collectValidationFailures(cause, failures)
	}
}

// instancePointer joins the instance-location tokens into an RFC 6901 JSON
// pointer, escaping "~" and "/" within tokens.
func instancePointer(tokens []string) string {
	var builder strings.Builder
	for _, token := range tokens {
		builder.WriteByte('/')
		token = strings.ReplaceAll(token, "~", "~0")
		builder.WriteString(strings.ReplaceAll(token, "/", "~1"))
	}
	return builder.String()
}

// failingKeyword returns the leaf keyword an error kind reports, such as
// "minimum" or "type"; kinds without a keyword path fall back to "schema".
func failingKeyword(kind jsonschema.ErrorKind) string {
	path := kind.KeywordPath()
	if len(path) == 0 {
		return "schema"
	}
	return path[len(path)-1]
}

// targetLocation renders a target as its slash path within the project, the
// same form the scanner uses in its own errors.
func targetLocation(target Target) string {
	return filepath.Join(target.Service, target.Color, target.Namespace)
}

// relativeTo renders path relative to root when possible, falling back to
// the path itself.
func relativeTo(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return rel
	}
	return path
}

// fileURL builds the file:// URL for an absolute path (handling both Unix
// paths and Windows drive paths such as C:\...).
func fileURL(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

// pathFromFileURL converts the Path component of a file:// URL back into an
// OS filesystem path (stripping the leading slash before a Windows drive
// letter like /C:/...).
func pathFromFileURL(urlPath string) string {
	if len(urlPath) >= 3 && urlPath[0] == '/' && urlPath[2] == ':' {
		urlPath = urlPath[1:]
	}
	return filepath.FromSlash(urlPath)
}
