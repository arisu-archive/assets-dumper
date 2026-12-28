package extractor

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type battleDBKind int

const (
	battleDBUnknown battleDBKind = iota
	battleDBLogicEffect
	battleDBLevelSkill
	battleDBSkillVisual
)

const (
	battleDBLogicEffectFile = "LogicEffectDataDBSchema.db"
	battleDBLevelSkillFile  = "LevelSkillDataDBSchema.db"
	battleDBSkillVisualFile = "SkillVisualEffectDataDBSchema.db"

	battleSpoolBufSize = 64 * 1024
	battleEmptyJSON    = "{\n  \"data_list\": []\n}\n"
	battleJSONPrefix   = "{\n  \"data_list\": [\n"
	battleJSONSuffix   = "\n  ]\n}\n"
	battleItemPrefix   = "    "
	battleItemIndent   = "  "
	battleItemSep      = ",\n"
)

var (
	// ErrBattleMissingKey indicates a battle database extraction was requested without a SQLCipher key.
	ErrBattleMissingKey = errors.New("battle database requires a SQLCipher key")
	// ErrBattleDBOpenFailed indicates opening a battle SQLCipher database failed.
	ErrBattleDBOpenFailed = errors.New("failed to open battle database")
	// ErrBattleDBVerifyFailed indicates SQLCipher key verification failed on a battle database.
	ErrBattleDBVerifyFailed = errors.New("failed to verify battle database SQLCipher key")
	// ErrBattleNoTables indicates a battle database has no extractable user tables.
	ErrBattleNoTables = errors.New("battle database contains no user tables")
	// ErrBattleInvalidMetadata indicates invalid table name or schema metadata in a battle database.
	ErrBattleInvalidMetadata = errors.New("battle database has invalid table metadata")
	// ErrBattleInvalidRow indicates a row with NULL, empty, or wrong-typed columns.
	ErrBattleInvalidRow = errors.New("battle database contains invalid or null row data")
	// ErrBattleDuplicateKey indicates a duplicate primary identity in a battle database table.
	ErrBattleDuplicateKey = errors.New("battle database contains duplicate row key")
	// ErrBattleIdentityMismatch indicates a SQL row key disagrees with the decoded DAO identity.
	ErrBattleIdentityMismatch = errors.New("battle database row key does not match decoded identity")
	// ErrBattleNilPayload indicates a battle DAO decoder returned a nil value.
	ErrBattleNilPayload = errors.New("battle DAO decoder returned nil payload")
)

type logicEffectRow struct {
	GroupID string `json:"GroupId"`
	Level   int32  `json:"Level"`
	Data    any    `json:"Data"`
}

type keyedSkillRow struct {
	Key  string `json:"Key"`
	Data any    `json:"Data"`
}

type logicEffectIdentity struct {
	groupID string
	level   int32
}

type battleExtractConfig struct {
	provider  BattleDAOProvider
	inputPath string
	key       []byte
	kind      battleDBKind
}

type battleTableRequest struct {
	provider  BattleDAOProvider
	db        *sql.DB
	kind      battleDBKind
	dbName    string
	tableName string
}

type battleSpool struct {
	dir    string
	files  []*os.File
	closed bool
}

type battleJSONWriter struct {
	bw      *bufio.Writer
	written int64
	count   int
}

func newBattleSpool() (*battleSpool, error) {
	dir, err := os.MkdirTemp("", "assets-dumper-battle-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create battle spool directory: %w", err)
	}
	return &battleSpool{dir: dir}, nil
}

func (s *battleSpool) createFile() (*os.File, error) {
	f, err := os.CreateTemp(s.dir, "table-*.json")
	if err != nil {
		return nil, fmt.Errorf("failed to create battle spool file: %w", err)
	}
	s.files = append(s.files, f)
	return f, nil
}

func (s *battleSpool) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true

	var errs []error
	for _, f := range s.files {
		if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			errs = append(errs, fmt.Errorf("failed to close battle spool file: %w", err))
		}
	}
	s.files = nil

	if s.dir != "" {
		if err := os.RemoveAll(s.dir); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove battle spool directory: %w", err))
		}
		s.dir = ""
	}
	return errors.Join(errs...)
}

func battleDBKindByPath(filePath string) (battleDBKind, bool) {
	base := filepath.Base(filePath)
	ext := filepath.Ext(base)
	if !strings.EqualFold(ext, ".db") {
		return battleDBUnknown, false
	}
	switch strings.TrimSuffix(base, ext) + ".db" {
	case battleDBLogicEffectFile:
		return battleDBLogicEffect, true
	case battleDBLevelSkillFile:
		return battleDBLevelSkill, true
	case battleDBSkillVisualFile:
		return battleDBSkillVisual, true
	default:
		return battleDBUnknown, false
	}
}

func battleExtractor(server resourceapi.Server, key []byte, kind battleDBKind) Extractor {
	return func(ctx context.Context, inputPath string) (*Result, error) {
		provider, err := getBattleDAOProvider(server)
		if err != nil {
			return nil, err
		}
		return extractBattleDatabase(ctx, battleExtractConfig{
			provider:  provider,
			inputPath: inputPath,
			key:       key,
			kind:      kind,
		})
	}
}

func extractBattleDatabase(ctx context.Context, cfg battleExtractConfig) (*Result, error) {
	db, err := openBattleDatabase(ctx, cfg.inputPath, cfg.key)
	if err != nil {
		return nil, err
	}

	spool, spoolErr := newBattleSpool()
	if spoolErr != nil {
		_ = db.Close()
		return nil, spoolErr
	}

	files, extractErr := extractBattleTables(ctx, cfg, db, spool)
	closeDBErr := db.Close()
	if extractErr != nil {
		_ = spool.Close()
		return nil, extractErr
	}
	if closeDBErr != nil {
		_ = spool.Close()
		return nil, fmt.Errorf("failed to close battle database %s: %w", filepath.Base(cfg.inputPath), closeDBErr)
	}

	fileName := filepath.Base(cfg.inputPath)
	folder := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	return &Result{
		rc:     spool,
		Folder: folder,
		Files:  files,
	}, nil
}

func openBattleDatabase(ctx context.Context, inputPath string, key []byte) (*sql.DB, error) {
	if len(key) == 0 {
		return nil, ErrBattleMissingKey
	}

	baseName := filepath.Base(inputPath)
	info, statErr := os.Stat(inputPath)
	if statErr != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrBattleDBOpenFailed, baseName)
	}

	absPath, absErr := filepath.Abs(inputPath)
	if absErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrBattleDBOpenFailed, baseName)
	}

	q := url.Values{}
	q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
	q.Set("_pragma_cipher_page_size", "4096")
	q.Set("mode", "ro")

	dsn := (&url.URL{
		Scheme:   "file",
		Path:     absPath,
		RawQuery: q.Encode(),
	}).String()

	db, openErr := sql.Open("sqlite3", dsn)
	if openErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrBattleDBOpenFailed, baseName)
	}
	db.SetMaxOpenConns(1)

	var count int
	verifyErr := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&count)
	if verifyErr != nil {
		_ = db.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("battle database verify canceled: %w", ctxErr)
		}
		return nil, fmt.Errorf("%w: %s", ErrBattleDBVerifyFailed, baseName)
	}

	return db, nil
}

func extractBattleTables(
	ctx context.Context,
	cfg battleExtractConfig,
	db *sql.DB,
	spool *battleSpool,
) ([]ExtractedFile, error) {
	dbName := filepath.Base(cfg.inputPath)
	tables, err := listBattleTables(ctx, db, dbName)
	if err != nil {
		return nil, err
	}

	files := make([]ExtractedFile, 0, len(tables))
	for _, tableName := range tables {
		req := battleTableRequest{
			provider:  cfg.provider,
			db:        db,
			kind:      cfg.kind,
			dbName:    dbName,
			tableName: tableName,
		}
		file, tableErr := extractBattleTable(ctx, req, spool)
		if tableErr != nil {
			return nil, tableErr
		}
		files = append(files, file)
	}

	return files, nil
}

func listBattleTables(ctx context.Context, db *sql.DB, dbName string) ([]string, error) {
	rows, err := db.QueryContext(
		ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("%w (%s): failed to enumerate tables", ErrBattleInvalidMetadata, dbName)
	}
	defer rows.Close()

	var tables []string
	seenStems := make(map[string]string)
	for rows.Next() {
		var name string
		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("%w (%s): failed to scan table name", ErrBattleInvalidMetadata, dbName)
		}
		if err = validateBattleTableName(name, seenStems, dbName); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("%w (%s): failed iterating tables", ErrBattleInvalidMetadata, dbName)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrBattleNoTables, dbName)
	}
	return tables, nil
}

func validateBattleTableName(name string, seenStems map[string]string, dbName string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("%w (%s): unsafe table name %q", ErrBattleInvalidMetadata, dbName, name)
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if prev, dup := seenStems[stem]; dup {
		return fmt.Errorf(
			"%w (%s): output filename collision between tables %q and %q",
			ErrBattleInvalidMetadata, dbName, prev, name,
		)
	}
	seenStems[stem] = name
	return nil
}

func validateBattleTableColumns(ctx context.Context, req battleTableRequest) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted
	query := "PRAGMA table_info(" + quoteSQLiteIdent(req.tableName) + ")"
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf(
			"%w (%s.%s): failed to inspect columns",
			ErrBattleInvalidMetadata, req.dbName, req.tableName,
		)
	}
	defer rows.Close()

	expected := expectedBattleColumns(req.kind)
	seen := make(map[string]struct{}, len(expected))
	for rows.Next() {
		var (
			cid        int
			colName    string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if scanErr := rows.Scan(&cid, &colName, &colType, &notNull, &defaultVal, &pk); scanErr != nil {
			return fmt.Errorf(
				"%w (%s.%s): failed to scan column metadata",
				ErrBattleInvalidMetadata, req.dbName, req.tableName,
			)
		}
		if _, ok := expected[colName]; !ok {
			return fmt.Errorf(
				"%w (%s.%s): unexpected column %q",
				ErrBattleInvalidMetadata, req.dbName, req.tableName, colName,
			)
		}
		if _, dup := seen[colName]; dup {
			return fmt.Errorf(
				"%w (%s.%s): duplicate column %q",
				ErrBattleInvalidMetadata, req.dbName, req.tableName, colName,
			)
		}
		seen[colName] = struct{}{}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf(
			"%w (%s.%s): failed iterating column metadata",
			ErrBattleInvalidMetadata, req.dbName, req.tableName,
		)
	}
	if len(seen) != len(expected) {
		return fmt.Errorf(
			"%w (%s.%s): missing required columns",
			ErrBattleInvalidMetadata, req.dbName, req.tableName,
		)
	}
	return nil
}

func expectedBattleColumns(kind battleDBKind) map[string]struct{} {
	switch kind {
	case battleDBLogicEffect:
		return map[string]struct{}{
			"GroupId": {},
			"Level":   {},
			"Bytes":   {},
		}
	case battleDBLevelSkill, battleDBSkillVisual:
		return map[string]struct{}{
			"Key":   {},
			"Bytes": {},
		}
	default:
		return nil
	}
}

func extractBattleTable(
	ctx context.Context,
	req battleTableRequest,
	spool *battleSpool,
) (ExtractedFile, error) {
	if err := validateBattleTableColumns(ctx, req); err != nil {
		return ExtractedFile{}, err
	}

	spoolFile, err := spool.createFile()
	if err != nil {
		return ExtractedFile{}, err
	}

	writer := newBattleJSONWriter(spoolFile)
	switch req.kind {
	case battleDBLogicEffect:
		err = streamLogicEffectRows(ctx, req, writer)
	case battleDBLevelSkill, battleDBSkillVisual:
		err = streamKeyedSkillRows(ctx, req, writer)
	default:
		err = fmt.Errorf("%w (%s): unsupported battle database kind", ErrBattleInvalidMetadata, req.dbName)
	}
	if err != nil {
		return ExtractedFile{}, err
	}

	written, finishErr := writer.finish()
	if finishErr != nil {
		return ExtractedFile{}, fmt.Errorf(
			"failed to finish battle table %s.%s: %w",
			req.dbName, req.tableName, finishErr,
		)
	}

	if _, seekErr := spoolFile.Seek(0, io.SeekStart); seekErr != nil {
		return ExtractedFile{}, fmt.Errorf(
			"failed to rewind battle spool for %s.%s: %w",
			req.dbName, req.tableName, seekErr,
		)
	}

	return ExtractedFile{
		Name:        req.tableName,
		Size:        uint64(written), //nolint:gosec // written is a non-negative byte counter
		Reader:      spoolFile,
		IsEncrypted: false,
	}, nil
}

func streamLogicEffectRows(ctx context.Context, req battleTableRequest, writer *battleJSONWriter) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted
	query := `SELECT typeof("GroupId"), "GroupId", typeof("Level"), "Level", typeof("Bytes"), "Bytes" FROM ` +
		quoteSQLiteIdent(req.tableName) +
		` ORDER BY "GroupId" COLLATE BINARY ASC, "Level" ASC`
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%w (%s.%s): query failed", ErrBattleInvalidMetadata, req.dbName, req.tableName)
	}
	defer rows.Close()

	var (
		hasPrev bool
		prev    logicEffectIdentity
	)
	for rows.Next() {
		row, id, scanErr := scanLogicEffectRow(rows, req)
		if scanErr != nil {
			return scanErr
		}
		if hasPrev && id == prev {
			return fmt.Errorf(
				"%w (%s.%s): GroupId=%q Level=%d",
				ErrBattleDuplicateKey, req.dbName, req.tableName, id.groupID, id.level,
			)
		}
		hasPrev = true
		prev = id

		if writeErr := writer.writeItem(row); writeErr != nil {
			return fmt.Errorf(
				"failed to write %s.%s[%s#%d]: %w",
				req.dbName, req.tableName, id.groupID, id.level, writeErr,
			)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("%w (%s.%s): row iteration failed", ErrBattleInvalidRow, req.dbName, req.tableName)
	}
	return nil
}

func scanLogicEffectRow(rows *sql.Rows, req battleTableRequest) (logicEffectRow, logicEffectIdentity, error) {
	var (
		groupType string
		groupVal  sql.NullString
		levelType string
		levelVal  sql.NullInt64
		bytesType string
		blob      []byte
	)
	if err := rows.Scan(&groupType, &groupVal, &levelType, &levelVal, &bytesType, &blob); err != nil {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): failed scanning row",
			ErrBattleInvalidRow, req.dbName, req.tableName,
		)
	}
	if groupType != "text" || !groupVal.Valid {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid GroupId storage type %q",
			ErrBattleInvalidRow, req.dbName, req.tableName, groupType,
		)
	}
	if levelType != "integer" || !levelVal.Valid || levelVal.Int64 < math.MinInt32 || levelVal.Int64 > math.MaxInt32 {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid Level for GroupId=%q",
			ErrBattleInvalidRow, req.dbName, req.tableName, groupVal.String,
		)
	}
	if bytesType != "blob" || len(blob) == 0 {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid Bytes blob for GroupId=%q Level=%d",
			ErrBattleInvalidRow, req.dbName, req.tableName, groupVal.String, levelVal.Int64,
		)
	}

	level32 := int32(levelVal.Int64)
	decoded, decErr := req.provider.DecodeLogicEffect(blob)
	if decErr != nil {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"failed decoding %s.%s[%s#%d]: %w",
			req.dbName, req.tableName, groupVal.String, level32, decErr,
		)
	}
	if idErr := verifyLogicEffectIdentity(decoded, groupVal.String, level32); idErr != nil {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s[%s#%d]): %w",
			ErrBattleIdentityMismatch, req.dbName, req.tableName, groupVal.String, level32, idErr,
		)
	}

	id := logicEffectIdentity{groupID: groupVal.String, level: level32}
	return logicEffectRow{
		GroupID: id.groupID,
		Level:   id.level,
		Data:    decoded,
	}, id, nil
}

func streamKeyedSkillRows(ctx context.Context, req battleTableRequest, writer *battleJSONWriter) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted
	query := `SELECT typeof("Key"), "Key", typeof("Bytes"), "Bytes" FROM ` +
		quoteSQLiteIdent(req.tableName) +
		` ORDER BY "Key" COLLATE BINARY ASC`
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%w (%s.%s): query failed", ErrBattleInvalidMetadata, req.dbName, req.tableName)
	}
	defer rows.Close()

	var (
		hasPrev bool
		prevKey string
	)
	for rows.Next() {
		row, scanErr := scanKeyedSkillRow(rows, req)
		if scanErr != nil {
			return scanErr
		}
		if hasPrev && row.Key == prevKey {
			return fmt.Errorf(
				"%w (%s.%s): Key=%q",
				ErrBattleDuplicateKey, req.dbName, req.tableName, row.Key,
			)
		}
		hasPrev = true
		prevKey = row.Key

		if writeErr := writer.writeItem(row); writeErr != nil {
			return fmt.Errorf(
				"failed to write %s.%s[%s]: %w",
				req.dbName, req.tableName, row.Key, writeErr,
			)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("%w (%s.%s): row iteration failed", ErrBattleInvalidRow, req.dbName, req.tableName)
	}
	return nil
}

func scanKeyedSkillRow(rows *sql.Rows, req battleTableRequest) (keyedSkillRow, error) {
	var (
		keyType   string
		keyVal    sql.NullString
		bytesType string
		blob      []byte
	)
	if err := rows.Scan(&keyType, &keyVal, &bytesType, &blob); err != nil {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s): failed scanning row",
			ErrBattleInvalidRow, req.dbName, req.tableName,
		)
	}
	if keyType != "text" || !keyVal.Valid {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s): invalid Key storage type %q",
			ErrBattleInvalidRow, req.dbName, req.tableName, keyType,
		)
	}
	if bytesType != "blob" || len(blob) == 0 {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s): invalid Bytes blob for Key=%q",
			ErrBattleInvalidRow, req.dbName, req.tableName, keyVal.String,
		)
	}

	decoded, decErr := decodeKeyedSkill(req.provider, req.kind, blob)
	if decErr != nil {
		return keyedSkillRow{}, fmt.Errorf(
			"failed decoding %s.%s[%s]: %w",
			req.dbName, req.tableName, keyVal.String, decErr,
		)
	}
	if idErr := verifyKeyedSkillIdentity(decoded, req.kind, keyVal.String); idErr != nil {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s[%s]): %w",
			ErrBattleIdentityMismatch, req.dbName, req.tableName, keyVal.String, idErr,
		)
	}

	return keyedSkillRow{
		Key:  keyVal.String,
		Data: decoded,
	}, nil
}

func decodeKeyedSkill(provider BattleDAOProvider, kind battleDBKind, blob []byte) (any, error) {
	switch kind {
	case battleDBLevelSkill:
		decoded, err := provider.DecodeSkillLogic(blob)
		if err != nil {
			return nil, fmt.Errorf("decode skill logic: %w", err)
		}
		return decoded, nil
	case battleDBSkillVisual:
		decoded, err := provider.DecodeSkillVisual(blob)
		if err != nil {
			return nil, fmt.Errorf("decode skill visual: %w", err)
		}
		return decoded, nil
	default:
		return nil, fmt.Errorf("%w: unsupported keyed battle database kind", ErrBattleInvalidMetadata)
	}
}

func verifyLogicEffectIdentity(decoded any, expectedGroupID string, expectedLevel int32) error {
	sv, err := derefStruct(decoded)
	if err != nil {
		return err
	}
	base := sv.FieldByName("LogicEffectDAOBase")
	if base.IsValid() && base.Kind() == reflect.Struct {
		sv = base
	}

	groupID, ok := readStringField(sv, "GroupId")
	if !ok {
		return errors.New("decoded LogicEffectDAO missing GroupId")
	}
	level, ok := readIntField(sv, "Level")
	if !ok {
		return errors.New("decoded LogicEffectDAO missing Level")
	}
	if groupID != expectedGroupID || level != int64(expectedLevel) {
		return fmt.Errorf(
			"decoded identity (%q, %d) != row (%q, %d)",
			groupID, level, expectedGroupID, expectedLevel,
		)
	}
	return nil
}

func verifyKeyedSkillIdentity(decoded any, kind battleDBKind, expectedKey string) error {
	sv, err := derefStruct(decoded)
	if err != nil {
		return err
	}
	var fieldName string
	switch kind {
	case battleDBLevelSkill:
		base := sv.FieldByName("SkillLogicDAOBase")
		if base.IsValid() && base.Kind() == reflect.Struct {
			sv = base
		}
		fieldName = "SkillDataKey"
	case battleDBSkillVisual:
		fieldName = "VisualDataKey"
	default:
		return errors.New("unsupported keyed battle database kind")
	}

	actualKey, ok := readStringField(sv, fieldName)
	if !ok {
		return fmt.Errorf("decoded DAO missing %s", fieldName)
	}
	if actualKey != expectedKey {
		return fmt.Errorf("decoded %s=%q != row Key=%q", fieldName, actualKey, expectedKey)
	}
	return nil
}

func derefStruct(v any) (reflect.Value, error) {
	if isNilPayload(v) {
		return reflect.Value{}, ErrBattleNilPayload
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return reflect.Value{}, ErrBattleNilPayload
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return reflect.Value{}, fmt.Errorf("decoded battle DAO is %s, expected struct", rv.Kind())
	}
	return rv, nil
}

func readStringField(sv reflect.Value, name string) (string, bool) {
	f := sv.FieldByName(name)
	if !f.IsValid() {
		return "", false
	}
	switch f.Kind() {
	case reflect.String:
		return f.String(), true
	case reflect.Pointer:
		if f.IsNil() || f.Elem().Kind() != reflect.String {
			return "", false
		}
		return f.Elem().String(), true
	default:
		return "", false
	}
}

func readIntField(sv reflect.Value, name string) (int64, bool) {
	f := sv.FieldByName(name)
	if !f.IsValid() {
		return 0, false
	}
	switch f.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return f.Int(), true
	default:
		return 0, false
	}
}

func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func newBattleJSONWriter(w io.Writer) *battleJSONWriter {
	return &battleJSONWriter{
		bw: bufio.NewWriterSize(w, battleSpoolBufSize),
	}
}

func (w *battleJSONWriter) writeString(s string) error {
	n, err := w.bw.WriteString(s)
	w.written += int64(n)
	if err != nil {
		return fmt.Errorf("write spool string: %w", err)
	}
	return nil
}

func (w *battleJSONWriter) writeBytes(b []byte) error {
	n, err := w.bw.Write(b)
	w.written += int64(n)
	if err != nil {
		return fmt.Errorf("write spool bytes: %w", err)
	}
	return nil
}

func (w *battleJSONWriter) writeItem(item any) error {
	encoded, err := json.MarshalIndent(item, battleItemPrefix, battleItemIndent)
	if err != nil {
		return fmt.Errorf("marshal battle row JSON: %w", err)
	}
	if w.count == 0 {
		if writeErr := w.writeString(battleJSONPrefix); writeErr != nil {
			return writeErr
		}
	} else {
		if writeErr := w.writeString(battleItemSep); writeErr != nil {
			return writeErr
		}
	}
	if writeErr := w.writeString(battleItemPrefix); writeErr != nil {
		return writeErr
	}
	if writeErr := w.writeBytes(encoded); writeErr != nil {
		return writeErr
	}
	w.count++
	return nil
}

func (w *battleJSONWriter) finish() (int64, error) {
	if w.count == 0 {
		if err := w.writeString(battleEmptyJSON); err != nil {
			return 0, err
		}
	} else {
		if err := w.writeString(battleJSONSuffix); err != nil {
			return 0, err
		}
	}
	if err := w.bw.Flush(); err != nil {
		return 0, fmt.Errorf("flush battle spool: %w", err)
	}
	return w.written, nil
}
