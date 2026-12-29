package exceldb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
)

// parseDataListDocument strictly parses a top-level ExcelDB JSON file containing
// only the "data_list" key (null or array of row objects).
func parseDataListDocument(data []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("JSON document must be a top-level object")
	}

	var doc struct {
		DataList []json.RawMessage `json:"data_list"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse ExcelDB JSON document: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("unexpected trailing JSON content")
		}
		return nil, fmt.Errorf("unexpected trailing JSON content: %w", err)
	}
	return doc.DataList, nil
}

// JSONSemanticallyEqual compares two JSON payloads for structural equality using
// exact rational comparison for JSON numbers (preserving full 64-bit integer precision
// while treating format-only differences such as -0.25, -0.250, and -2.5e-1 as equal).
func JSONSemanticallyEqual(a, b []byte) (bool, error) {
	ta := bytes.TrimSpace(a)
	tb := bytes.TrimSpace(b)
	if bytes.Equal(ta, tb) {
		if _, err := decodeCanonicalJSON(tb); err != nil {
			return false, err
		}
		return true, nil
	}
	va, err := decodeCanonicalJSON(ta)
	if err != nil {
		return false, err
	}
	vb, err := decodeCanonicalJSON(tb)
	if err != nil {
		return false, err
	}
	return jsonValuesEqual(va, vb), nil
}

func jsonValuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}

	switch va := a.(type) {
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case json.Number:
		vb, ok := b.(json.Number)
		return ok && jsonNumbersEqual(va, vb)
	case []any:
		vb, ok := b.([]any)
		return ok && jsonSlicesEqual(va, vb)
	case map[string]any:
		vb, ok := b.(map[string]any)
		return ok && jsonMapsEqual(va, vb)
	default:
		return false
	}
}

func jsonNumbersEqual(a, b json.Number) bool {
	if a == b {
		return true
	}
	ra, okA := new(big.Rat).SetString(string(a))
	rb, okB := new(big.Rat).SetString(string(b))
	if !okA || !okB {
		return false
	}
	return ra.Cmp(rb) == 0
}

func jsonSlicesEqual(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !jsonValuesEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func jsonMapsEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !jsonValuesEqual(va, vb) {
			return false
		}
	}
	return true
}

func decodeCanonicalJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("unexpected trailing JSON content")
		}
		return nil, fmt.Errorf("unexpected trailing JSON content: %w", err)
	}
	return v, nil
}
