package extractor

import (
	"errors"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/battle"
	"github.com/arisu-archive/assets-dumper/internal/rawdata"
)

var (
	// ErrZipIntegrity indicates a ZIP entry failed decryption, decompression, size, or CRC32 verification.
	ErrZipIntegrity = archive.ErrZipIntegrity
	// ErrUnsafePath indicates an archive or catalog entry contains an unsafe relative path.
	ErrUnsafePath = atomicfile.ErrUnsafePath
	// ErrNestedPatchPack indicates a nested TablePatchPack archive was passed without a TableCatalog.
	ErrNestedPatchPack = archive.ErrNestedPatchPack
	// ErrConflictingCatalogAndKey indicates catalog-driven raw extraction was combined with a database key.
	ErrConflictingCatalogAndKey = errors.New("cannot use catalog raw extraction with database key")
	// ErrCatalogMismatch indicates an archive or its contents disagree with the supplied TableCatalog.
	ErrCatalogMismatch = rawdata.ErrCatalogMismatch
	// ErrDestinationCollision indicates two outputs collide case-insensitively on the same destination path.
	ErrDestinationCollision = atomicfile.ErrDestinationCollision
	// ErrDecryptorNotFound indicates no FlatData decryptor applies to an archive entry.
	ErrDecryptorNotFound = errors.New("decryptor not found")

	// ErrBattleMissingKey indicates a battle database extraction was requested without a SQLCipher key.
	ErrBattleMissingKey = battle.ErrMissingKey
	// ErrBattleDBOpenFailed indicates opening a battle SQLCipher database failed.
	ErrBattleDBOpenFailed = battle.ErrDBOpenFailed
	// ErrBattleDBVerifyFailed indicates SQLCipher key verification failed on a battle database.
	ErrBattleDBVerifyFailed = battle.ErrDBVerifyFailed
	// ErrBattleNoTables indicates a battle database has no extractable user tables.
	ErrBattleNoTables = battle.ErrNoTables
	// ErrBattleInvalidMetadata indicates invalid table name or schema metadata in a battle database.
	ErrBattleInvalidMetadata = battle.ErrInvalidMetadata
	// ErrBattleInvalidRow indicates a row with NULL, empty, or wrong-typed columns.
	ErrBattleInvalidRow = battle.ErrInvalidRow
	// ErrBattleDuplicateKey indicates a duplicate primary identity in a battle database table.
	ErrBattleDuplicateKey = battle.ErrDuplicateKey
	// ErrBattleIdentityMismatch indicates a SQL row key disagrees with the decoded DAO identity.
	ErrBattleIdentityMismatch = battle.ErrIdentityMismatch
	// ErrBattleNilPayload indicates a battle DAO decoder returned a nil value.
	ErrBattleNilPayload = battle.ErrNilPayload
)
