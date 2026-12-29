package cli

import (
	"errors"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

var (
	// ErrInvalidServer indicates an unsupported or empty server region flag.
	ErrInvalidServer = resourceapi.ErrInvalidServer
	// ErrInvalidInputPath indicates an empty or invalid input path flag.
	ErrInvalidInputPath = errors.New("invalid input path")
	// ErrInvalidOutputPath indicates an empty or invalid output path flag.
	ErrInvalidOutputPath = errors.New("invalid output path")
	// ErrInvalidBasePath indicates an empty or invalid base path flag.
	ErrInvalidBasePath = errors.New("invalid base path")
	// ErrInvalidKey indicates a malformed or empty base64 SQLCipher key.
	ErrInvalidKey = errors.New("invalid key: must be a base64-encoded string")
	// ErrConflictingKeyFlags indicates both --key and --key-stdin were provided.
	ErrConflictingKeyFlags = errors.New("cannot specify both --key and --key-stdin")
	// ErrConflictingCatalogFlags indicates --catalog was combined with --key or --key-stdin.
	ErrConflictingCatalogFlags = errors.New("cannot specify --catalog with --key or --key-stdin")
	// ErrInvalidCatalogPath indicates an empty or whitespace-only --catalog flag value.
	ErrInvalidCatalogPath = errors.New("invalid catalog path")
)
