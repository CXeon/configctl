package v1

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ErrInvalidPayload reports a payload or manifest document that violates the
// v1 release protocol.
var ErrInvalidPayload = errors.New("invalid configuration payload")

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
