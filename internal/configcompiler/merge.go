package configcompiler

import (
	"fmt"
	"strings"
)

// mergeDisjoint merges the plain and secret fragments of one layer. Both
// fragments describe the same namespace, so any path defined by both — leaf
// or structural — is a collision reported as ErrSecretCollision. The result
// deep-copies both inputs and unions their sensitive paths.
func mergeDisjoint(plain, secret Document) (Document, error) {
	data, err := mergeDisjointMaps(plain.Data, secret.Data, "")
	if err != nil {
		return Document{}, err
	}
	return Document{
		Data:           data,
		SensitivePaths: unionPointers(plain.SensitivePaths, secret.SensitivePaths),
	}, nil
}

func mergeDisjointMaps(plain, secret map[string]any, prefix string) (map[string]any, error) {
	merged := make(map[string]any, len(plain)+len(secret))
	for key, plainValue := range plain {
		secretValue, exists := secret[key]
		if !exists {
			merged[key] = deepCopyValue(plainValue)
			continue
		}
		plainMap, plainIsMap := plainValue.(map[string]any)
		secretMap, secretIsMap := secretValue.(map[string]any)
		if plainIsMap && secretIsMap {
			nested, err := mergeDisjointMaps(plainMap, secretMap, prefix+"/"+escapePointerToken(key))
			if err != nil {
				return nil, err
			}
			merged[key] = nested
			continue
		}
		return nil, fmt.Errorf("%w at %q", ErrSecretCollision, prefix+"/"+escapePointerToken(key))
	}
	for key, secretValue := range secret {
		if _, exists := plain[key]; !exists {
			merged[key] = deepCopyValue(secretValue)
		}
	}
	return merged, nil
}

// overlay merges higher over base: map over map recurses, scalars and slices
// replace wholesale, and any map versus non-map change between layers fails
// with ErrTypeConflict. The result never aliases input maps or slices, and
// carries the union of both sensitive path sets.
func overlay(base, higher Document) (Document, error) {
	data, err := overlayMaps(base.Data, higher.Data, "")
	if err != nil {
		return Document{}, err
	}
	return Document{
		Data:           data,
		SensitivePaths: unionPointers(base.SensitivePaths, higher.SensitivePaths),
	}, nil
}

func overlayMaps(base, higher map[string]any, prefix string) (map[string]any, error) {
	merged := make(map[string]any, len(base)+len(higher))
	for key, baseValue := range base {
		higherValue, exists := higher[key]
		if !exists {
			merged[key] = deepCopyValue(baseValue)
			continue
		}
		value, err := overlayValue(baseValue, higherValue, prefix+"/"+escapePointerToken(key))
		if err != nil {
			return nil, err
		}
		merged[key] = value
	}
	for key, higherValue := range higher {
		if _, exists := base[key]; !exists {
			merged[key] = deepCopyValue(higherValue)
		}
	}
	return merged, nil
}

func overlayValue(base, higher any, pointer string) (any, error) {
	baseMap, baseIsMap := base.(map[string]any)
	higherMap, higherIsMap := higher.(map[string]any)
	if baseIsMap && higherIsMap {
		return overlayMaps(baseMap, higherMap, pointer)
	}
	if valueKind(base) == valueKind(higher) {
		return deepCopyValue(higher), nil
	}
	return nil, fmt.Errorf("%w at %q", ErrTypeConflict, pointer)
}

const (
	kindScalar = iota
	kindSlice
	kindMap
)

// valueKind classifies values into maps, slices and scalars. YAML null is an
// ordinary scalar, so a higher layer can overwrite with null but never
// delete an inherited key or silently change its structure.
func valueKind(value any) int {
	switch value.(type) {
	case map[string]any:
		return kindMap
	case []any:
		return kindSlice
	default:
		return kindScalar
	}
}

// collectLeafPointers returns the RFC 6901 JSON Pointer of every leaf in
// value: scalars, nulls and whole slices. Pointer tokens escape "~" and "/"
// so configuration keys cannot forge path structure.
func collectLeafPointers(value map[string]any) map[string]struct{} {
	pointers := make(map[string]struct{})
	collectLeafPointersInto(value, "", pointers)
	return pointers
}

func collectLeafPointersInto(value map[string]any, prefix string, pointers map[string]struct{}) {
	for key, child := range value {
		pointer := prefix + "/" + escapePointerToken(key)
		if childMap, ok := child.(map[string]any); ok {
			collectLeafPointersInto(childMap, pointer, pointers)
			continue
		}
		pointers[pointer] = struct{}{}
	}
}

func escapePointerToken(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

// unionPointers returns a fresh set holding every pointer of both inputs.
func unionPointers(left, right map[string]struct{}) map[string]struct{} {
	union := make(map[string]struct{}, len(left)+len(right))
	for pointer := range left {
		union[pointer] = struct{}{}
	}
	for pointer := range right {
		union[pointer] = struct{}{}
	}
	return union
}

// deepCopyValue copies every nested map and slice so compiled targets never
// share mutable collections.
func deepCopyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for key, child := range typed {
			copied[key] = deepCopyValue(child)
		}
		return copied
	case []any:
		copied := make([]any, len(typed))
		for index, child := range typed {
			copied[index] = deepCopyValue(child)
		}
		return copied
	default:
		return typed
	}
}
