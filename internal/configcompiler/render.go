package configcompiler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/goccy/go-yaml"
)

// ErrRedaction reports a sensitive path that could not be redacted from a
// rendered effective configuration: a malformed RFC 6901 pointer, one that is
// absent from the data, one that crosses a non-object value, or one that
// addresses an object instead of a leaf. Silently leaving a secret visible is
// unsafe, so every such state fails the render. Error text carries the
// offending pointer only — never configuration values.
var ErrRedaction = errors.New("cannot redact sensitive path")

// redactedLiteral replaces every sensitive leaf value in rendered output.
const redactedLiteral = "<redacted>"

// RenderRedactedYAML renders one effective configuration as YAML for human
// inspection. The input is never mutated: the data is deep-copied, every
// leaf addressed by SensitivePaths is replaced by "<redacted>", and the copy
// travels through a deterministic JSON round trip — encoding/json orders
// object keys — before YAML encoding, so repeated renders are byte-identical.
// No unredacted rendering API exists.
func RenderRedactedYAML(effective EffectiveConfig) ([]byte, error) {
	redacted, _ := deepCopyValue(effective.Data).(map[string]any)
	for _, pointer := range slices.Sorted(maps.Keys(effective.SensitivePaths)) {
		if err := redactPointer(redacted, pointer); err != nil {
			return nil, fmt.Errorf("render service %q color %q namespace %q: %w",
				effective.Target.Service, effective.Target.Color, effective.Target.Namespace, err)
		}
	}
	canonical, err := configdist.Encode(redacted)
	if err != nil {
		return nil, fmt.Errorf("render service %q color %q namespace %q: cannot canonicalize redacted data: %w",
			effective.Target.Service, effective.Target.Color, effective.Target.Namespace, err)
	}
	sorted, err := decodeCanonicalJSON(canonical)
	if err != nil {
		return nil, fmt.Errorf("render service %q color %q namespace %q: cannot canonicalize redacted data: %w",
			effective.Target.Service, effective.Target.Color, effective.Target.Namespace, err)
	}
	return yaml.Marshal(sorted)
}

// redactPointer replaces the value addressed by one RFC 6901 JSON Pointer in
// root with the redaction literal, in place. Reference tokens unescape ~0 and
// ~1. The pointer must address an existing leaf value: a malformed pointer, a
// missing key, navigation through a value that is not an object, or a target
// that is itself an object all fail with ErrRedaction.
func redactPointer(root map[string]any, pointer string) error {
	tokens, err := parsePointerTokens(pointer)
	if err != nil {
		return err
	}
	parent := root
	for _, token := range tokens[:len(tokens)-1] {
		child, exists := parent[token]
		if !exists {
			return fmt.Errorf("%w: %q does not exist", ErrRedaction, pointer)
		}
		childMap, isMap := child.(map[string]any)
		if !isMap {
			return fmt.Errorf("%w: %q crosses a value that is not an object", ErrRedaction, pointer)
		}
		parent = childMap
	}
	leaf := tokens[len(tokens)-1]
	value, exists := parent[leaf]
	if !exists {
		return fmt.Errorf("%w: %q does not exist", ErrRedaction, pointer)
	}
	if _, isMap := value.(map[string]any); isMap {
		return fmt.Errorf("%w: %q addresses an object, not a leaf", ErrRedaction, pointer)
	}
	parent[leaf] = redactedLiteral
	return nil
}

// parsePointerTokens splits an RFC 6901 JSON Pointer into unescaped reference
// tokens. The pointer must be non-empty, start with "/", and escape every "~"
// as "~0" or "~1".
func parsePointerTokens(pointer string) ([]string, error) {
	if pointer == "" {
		return nil, fmt.Errorf("%w: pointer is empty", ErrRedaction)
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("%w: %q does not start with '/'", ErrRedaction, pointer)
	}
	rawTokens := strings.Split(pointer[1:], "/")
	tokens := make([]string, len(rawTokens))
	for index, raw := range rawTokens {
		token, err := unescapePointerToken(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %q has an invalid escape", ErrRedaction, pointer)
		}
		tokens[index] = token
	}
	return tokens, nil
}

// unescapePointerToken reverses RFC 6901 escaping, "~1" before "~0", and
// rejects any "~" not followed by "0" or "1".
func unescapePointerToken(token string) (string, error) {
	for index := 0; index < len(token); index++ {
		if token[index] != '~' {
			continue
		}
		if index+1 >= len(token) || (token[index+1] != '0' && token[index+1] != '1') {
			return "", errors.New("invalid escape")
		}
		index++
	}
	token = strings.ReplaceAll(token, "~1", "/")
	return strings.ReplaceAll(token, "~0", "~"), nil
}

// decodeCanonicalJSON decodes the canonical JSON produced by configdist.Encode
// for the redacted copy. UseNumber keeps each number's exact literal so
// integers survive the round trip; restoreJSONNumbers then converts them back
// into Go numbers because go-yaml would otherwise quote json.Number values
// as strings.
func decodeCanonicalJSON(payload []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	restoreJSONNumbers(value)
	return value, nil
}

// restoreJSONNumbers converts every json.Number nested in value back into an
// integer or float, in place, preserving the original numeric values through
// the canonical JSON round trip.
func restoreJSONNumbers(value map[string]any) {
	for key, child := range value {
		value[key] = restoreJSONNumber(child)
	}
}

func restoreJSONNumber(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		restoreJSONNumbers(typed)
		return typed
	case []any:
		for index, child := range typed {
			typed[index] = restoreJSONNumber(child)
		}
		return typed
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer
		}
		if unsigned, err := strconv.ParseUint(typed.String(), 10, 64); err == nil {
			return unsigned
		}
		if float, err := typed.Float64(); err == nil {
			return float
		}
		return typed.String()
	default:
		return value
	}
}
