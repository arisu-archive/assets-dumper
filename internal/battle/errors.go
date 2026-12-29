package battle

import "errors"

var (
	// ErrMissingKey indicates a battle database extraction was requested without a SQLCipher key.
	ErrMissingKey = errors.New("battle database requires a SQLCipher key")
	// ErrDBOpenFailed indicates opening a battle SQLCipher database failed.
	ErrDBOpenFailed = errors.New("failed to open battle database")
	// ErrDBVerifyFailed indicates SQLCipher key verification failed on a battle database.
	ErrDBVerifyFailed = errors.New("failed to verify battle database SQLCipher key")
	// ErrNoTables indicates a battle database has no extractable user tables.
	ErrNoTables = errors.New("battle database contains no user tables")
	// ErrInvalidMetadata indicates invalid table name or schema metadata in a battle database.
	ErrInvalidMetadata = errors.New("battle database has invalid table metadata")
	// ErrInvalidRow indicates a row with NULL, empty, or wrong-typed columns.
	ErrInvalidRow = errors.New("battle database contains invalid or null row data")
	// ErrDuplicateKey indicates a duplicate primary identity in a battle database table.
	ErrDuplicateKey = errors.New("battle database contains duplicate row key")
	// ErrIdentityMismatch indicates a SQL row key disagrees with the decoded DAO identity.
	ErrIdentityMismatch = errors.New("battle database row key does not match decoded identity")
	// ErrNilPayload indicates a battle DAO decoder returned a nil value.
	ErrNilPayload = errors.New("battle DAO decoder returned nil payload")
)
