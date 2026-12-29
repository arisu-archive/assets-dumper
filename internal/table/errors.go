package table

import (
	"errors"
	"fmt"
)

var (
	// ErrUnknownServer indicates an unsupported resourceapi.Server was supplied.
	ErrUnknownServer = errors.New("unsupported server")
	// ErrSchemaNotFound indicates no generated FlatBuffers schema matches the requested table name.
	ErrSchemaNotFound = errors.New("table schema not found")
	// ErrFlatbufferUnmarshal indicates FlatBuffers deserialization failed or panicked.
	ErrFlatbufferUnmarshal = errors.New("failed to unmarshal flatbuffer")
	// ErrFlatbufferMarshal indicates FlatBuffers serialization failed or panicked.
	ErrFlatbufferMarshal = errors.New("failed to marshal flatbuffer")
	// ErrRoundTripMismatch indicates an original binary cannot be faithfully round-tripped by its schema.
	ErrRoundTripMismatch = errors.New("wire-level round-trip check failed")
)

// RoundTripError identifies the exact table, field path, and reason why an
// unmodified original FlatBuffers binary failed wire-level round-trip verification.
type RoundTripError struct {
	Table  string
	Field  string
	Reason string
}

// Error implements the error interface.
func (e *RoundTripError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s: table %q field %s: %s", ErrRoundTripMismatch, e.Table, e.Field, e.Reason)
	}
	return fmt.Sprintf("%s: table %q: %s", ErrRoundTripMismatch, e.Table, e.Reason)
}

// Unwrap returns ErrRoundTripMismatch so errors.Is matches sentinel checks.
func (*RoundTripError) Unwrap() error {
	return ErrRoundTripMismatch
}
