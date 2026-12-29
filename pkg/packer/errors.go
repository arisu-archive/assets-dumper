package packer

import (
	"errors"
	"fmt"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/exceldb"
	"github.com/arisu-archive/assets-dumper/internal/table"
)

var (
	// ErrInvalidRequest indicates a required Pack Request field is missing or invalid.
	ErrInvalidRequest = errors.New("invalid pack request")
	// ErrUnsupportedBase indicates the base file format is not supported for packing.
	ErrUnsupportedBase = errors.New("unsupported base file for pack")
	// ErrUnknownInput indicates an input file does not match any entry or table in the base file.
	ErrUnknownInput = errors.New("input file not found in base archive")
	// ErrRoundTripMismatch indicates an unmodified base table cannot round-trip faithfully.
	ErrRoundTripMismatch = table.ErrRoundTripMismatch
	// ErrPrimaryKeyModified indicates an edited ExcelDB row modified or reordered a key column.
	ErrPrimaryKeyModified = exceldb.ErrPrimaryKeyModified
	// ErrRowCountMismatch indicates an edited ExcelDB JSON table adds or removes rows.
	ErrRowCountMismatch = exceldb.ErrRowCountMismatch
	// ErrSchemaNotFound indicates no FlatBuffers schema is available to safely re-encode an entry.
	ErrSchemaNotFound = table.ErrSchemaNotFound
	// ErrZipIntegrity indicates a ZIP archive or staged output failed integrity verification.
	ErrZipIntegrity = archive.ErrZipIntegrity
	// ErrDestinationCollision indicates two input files collide case-insensitively on the same target.
	ErrDestinationCollision = atomicfile.ErrDestinationCollision
	// ErrUnsafePath indicates an archive or output path failed safety validation.
	ErrUnsafePath = atomicfile.ErrUnsafePath
)

// RoundTripError identifies the exact table, field path, and reason why an
// unmodified base table failed wire-level round-trip verification before packing.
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

func translateRoundTripError(err error) error {
	var rtErr *table.RoundTripError
	if errors.As(err, &rtErr) {
		return &RoundTripError{
			Table:  rtErr.Table,
			Field:  rtErr.Field,
			Reason: rtErr.Reason,
		}
	}
	return err
}
