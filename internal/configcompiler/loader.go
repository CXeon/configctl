package configcompiler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/goccy/go-yaml"
)

// loadPlain reads and parses one plain configuration fragment. Read failures —
// including entries the scanner cannot distinguish from regular files, such
// as fifos or sockets — are reported as ErrUnreadableSource.
func loadPlain(path string) (Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Document{}, fmt.Errorf("%w: cannot read %q: %w", ErrUnreadableSource, path, err)
	}
	return parseDocument(path, data)
}

// loadSecret decrypts one fragment in memory through decryptor and parses the
// plaintext. The plaintext never reaches an error message: parse failures are
// reduced to ErrInvalidYAML with the path and position only.
func loadSecret(ctx context.Context, path string, decryptor Decryptor) (Document, error) {
	plaintext, err := decryptor.Decrypt(ctx, path)
	if err != nil {
		return Document{}, fmt.Errorf("cannot decrypt %q: %w", path, err)
	}
	document, err := parseDocument(path, plaintext)
	if err != nil {
		return Document{}, err
	}
	document.SensitivePaths = collectLeafPointers(document.Data)
	return document, nil
}

// parseDocument decodes one YAML document into string-keyed maps. The library
// defaults reject duplicate keys; nested mappings decode as map[string]any;
// YAML null stays an ordinary nil value instead of deleting keys. A document
// whose root is not an object, including an empty document or a multi-document
// YAML stream, is rejected.
func parseDocument(path string, data []byte) (Document, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return Document{}, fmt.Errorf("%w: %q: document root is not an object", ErrInvalidYAML, path)
		}
		return Document{}, newInvalidYAMLError(path, err)
	}
	if root == nil {
		return Document{}, fmt.Errorf("%w: %q: document root is not an object", ErrInvalidYAML, path)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Document{}, fmt.Errorf("%w: %q: multiple YAML documents are not allowed", ErrInvalidYAML, path)
		}
		return Document{}, newInvalidYAMLError(path, err)
	}
	return Document{Data: root}, nil
}

// newInvalidYAMLError reports err as ErrInvalidYAML for path without wrapping
// the library error, whose text embeds source content that may hold secrets.
// Only the position the library error carries is safe to reuse.
func newInvalidYAMLError(path string, err error) error {
	line, column := yamlErrorPosition(err)
	if line > 0 || column > 0 {
		return fmt.Errorf("%w: %q at line %d column %d", ErrInvalidYAML, path, line, column)
	}
	return fmt.Errorf("%w: %q", ErrInvalidYAML, path)
}

// yamlErrorPosition extracts the line and column carried by a go-yaml parse
// error, if any.
func yamlErrorPosition(err error) (int, int) {
	var yamlErr yaml.Error
	if !errors.As(err, &yamlErr) {
		return 0, 0
	}
	token := yamlErr.GetToken()
	if token == nil {
		return 0, 0
	}
	return token.Position.Line, token.Position.Column
}
