package extract

import "errors"

var (
	ErrInvalidInputPath        = errors.New("invalid input path")
	ErrInvalidOutputPath       = errors.New("invalid output path")
	ErrInvalidServer           = errors.New("invalid server")
	ErrInvalidKey              = errors.New("invalid key: must be a base64-encoded string")
	ErrConflictingKeyFlags     = errors.New("cannot specify both --key and --key-stdin")
	ErrConflictingCatalogFlags = errors.New("cannot specify --catalog with --key or --key-stdin")
	ErrInvalidCatalogPath      = errors.New("invalid catalog path")
)
