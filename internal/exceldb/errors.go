package exceldb

import "errors"

var (
	// ErrDBOpenFailed indicates opening a SQLite or SQLCipher database failed.
	ErrDBOpenFailed = errors.New("failed to open excel database")
	// ErrDBVerifyFailed indicates SQLCipher key or database header verification failed.
	ErrDBVerifyFailed = errors.New("failed to verify excel database key")
	// ErrInvalidTable indicates an ExcelDB table has missing or unusable metadata.
	ErrInvalidTable = errors.New("invalid excel database table")
	// ErrRowCountMismatch indicates an edited ExcelDB JSON table adds or deletes rows.
	ErrRowCountMismatch = errors.New("excel database row count mismatch")
	// ErrPrimaryKeyModified indicates an edited ExcelDB row modified or reordered a key column.
	ErrPrimaryKeyModified = errors.New("excel database key column modified")
	// ErrUnknownInputTable indicates an input JSON table does not match any table in the base database.
	ErrUnknownInputTable = errors.New("input table not found in base database")
	// ErrIntegrityCheckFailed indicates the packed database failed post-write verification.
	ErrIntegrityCheckFailed = errors.New("packed excel database failed verification")
)
