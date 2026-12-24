package configcompiler

import (
	"context"
	"errors"
	"fmt"

	"github.com/CXeon/configctl/internal/configdist"
)

var (
	// ErrInvalidYAML reports a configuration document that could not be parsed
	// as a YAML object. The library error text embeds document content, which
	// may hold secrets, so it is never wrapped: only the file path and, when
	// available, line and column accompany this error.
	ErrInvalidYAML = errors.New("invalid configuration yaml")
	// ErrTypeConflict reports the same configuration path holding values of
	// incompatible kinds in different inheritance layers.
	ErrTypeConflict = errors.New("configuration type conflict")
	// ErrSecretCollision reports a decrypted secret fragment defining a path
	// that the same layer's plain fragment also defines.
	ErrSecretCollision = errors.New("plain and secret configuration collision")
	// ErrUnreadableSource reports a declared fragment that could not be read,
	// for example a fifo or socket entry the scanner registered as a path.
	ErrUnreadableSource = errors.New("unreadable configuration source")
	// ErrPayloadTooLarge reports a compiled effective configuration whose
	// deterministic JSON encoding exceeds configdist.MaxPayloadBytes.
	ErrPayloadTooLarge = errors.New("compiled configuration payload too large")
)

// Decryptor decrypts one SOPS-encrypted fragment in memory. Implementations
// receive the fragment path and return the plaintext document bytes.
type Decryptor interface {
	Decrypt(ctx context.Context, path string) ([]byte, error)
}

// Document is one parsed configuration fragment. SensitivePaths holds the
// RFC 6901 JSON Pointer of every leaf the fragment contributed from a
// decrypted secret; plain fragments carry none.
type Document struct {
	Data           map[string]any
	SensitivePaths map[string]struct{}
}

// EffectiveConfig is the compiled result for one target: the merged data,
// its deterministic JSON encoding, the encoding's checksum, and the union of
// sensitive paths across every merged secret fragment.
type EffectiveConfig struct {
	Target         Target
	Data           map[string]any
	Payload        []byte
	SHA256         string
	SensitivePaths map[string]struct{}
}

// CompiledProject holds every target's effective configuration for one
// scanned source project, ordered by service, color and namespace.
type CompiledProject struct {
	Scope   configdist.ProjectScope
	Configs []EffectiveConfig
}

// Compile merges every target's layers in inheritance order — project clear,
// service clear, then service color — and encodes each result
// deterministically. Each fragment is read or decrypted at most once per
// call, and merged results are deep copies, so compiled targets never share
// mutable maps or slices.
func Compile(ctx context.Context, source *SourceProject, decryptor Decryptor) (*CompiledProject, error) {
	if source == nil {
		return nil, errors.New("configcompiler: source project is nil")
	}
	targets := source.Targets()
	compiled := &CompiledProject{
		Scope:   source.Scope,
		Configs: make([]EffectiveConfig, 0, len(targets)),
	}
	documents := documentCache{
		plain:  make(map[string]Document),
		secret: make(map[string]Document),
	}
	for _, target := range targets {
		effective := Document{Data: make(map[string]any)}
		for _, layer := range source.Layers(target) {
			document, err := documents.layer(ctx, layer, decryptor)
			if err != nil {
				return nil, fmt.Errorf("compile service %q color %q namespace %q: %w",
					target.Service, target.Color, target.Namespace, err)
			}
			merged, err := overlay(effective, document)
			if err != nil {
				return nil, fmt.Errorf("compile service %q color %q namespace %q: %w",
					target.Service, target.Color, target.Namespace, err)
			}
			effective = merged
		}
		payload, err := configdist.Encode(effective.Data)
		if err != nil {
			return nil, fmt.Errorf("compile service %q color %q namespace %q: %w",
				target.Service, target.Color, target.Namespace, err)
		}
		if len(payload) > configdist.MaxPayloadBytes {
			return nil, fmt.Errorf("compile service %q color %q namespace %q: %w (%d bytes exceeds limit %d)",
				target.Service, target.Color, target.Namespace, ErrPayloadTooLarge, len(payload), configdist.MaxPayloadBytes)
		}
		compiled.Configs = append(compiled.Configs, EffectiveConfig{
			Target:         target,
			Data:           effective.Data,
			Payload:        payload,
			SHA256:         configdist.Checksum(payload),
			SensitivePaths: effective.SensitivePaths,
		})
	}
	return compiled, nil
}

// Config returns the effective configuration compiled for target.
func (p *CompiledProject) Config(target Target) (EffectiveConfig, bool) {
	for _, config := range p.Configs {
		if config.Target == target {
			return config, true
		}
	}
	return EffectiveConfig{}, false
}

// documentCache reads each fragment at most once per Compile call, so every
// target merges a consistent snapshot of the source tree. Because the merge
// functions deep-copy their inputs, cached documents are never aliased into
// compiled results.
type documentCache struct {
	plain  map[string]Document
	secret map[string]Document
}

// layer loads one source layer: its plain and decrypted secret fragments
// merged without overlap.
func (c *documentCache) layer(ctx context.Context, layer SourceLayer, decryptor Decryptor) (Document, error) {
	var plain, secret Document
	if layer.PlainPath != "" {
		document, err := loadCached(c.plain, layer.PlainPath, func() (Document, error) {
			return loadPlain(layer.PlainPath)
		})
		if err != nil {
			return Document{}, err
		}
		plain = document
	}
	if layer.SecretPath != "" {
		document, err := loadCached(c.secret, layer.SecretPath, func() (Document, error) {
			return loadSecret(ctx, layer.SecretPath, decryptor)
		})
		if err != nil {
			return Document{}, err
		}
		secret = document
	}
	switch {
	case layer.PlainPath == "":
		return secret, nil
	case layer.SecretPath == "":
		return plain, nil
	default:
		return mergeDisjoint(plain, secret)
	}
}

func loadCached(cache map[string]Document, path string, load func() (Document, error)) (Document, error) {
	if document, ok := cache[path]; ok {
		return document, nil
	}
	document, err := load()
	if err != nil {
		return Document{}, err
	}
	cache[path] = document
	return document, nil
}
