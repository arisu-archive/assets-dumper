package battle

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

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	_ "github.com/mutecomm/go-sqlcipher/v4" // sqlite3 driver with sqlcipher support.
)

type dbKind int

const (
	kindUnknown dbKind = iota
	kindLogicEffect
	kindLevelSkill
	kindSkillVisual
)

const (
	logicEffectFile = "LogicEffectDataDBSchema.db"
	levelSkillFile  = "LevelSkillDataDBSchema.db"
	skillVisualFile = "SkillVisualEffectDataDBSchema.db"

	streamBufSize    = 64 * 1024
	battleEmptyJSON  = "{\n  \"data_list\": []\n}\n"
	battleJSONPrefix = "{\n  \"data_list\": [\n"
	battleJSONSuffix = "\n  ]\n}\n"
	battleItemPrefix = "    "
	battleItemIndent = "  "
	battleItemSep    = ",\n"
)

// ExtractConfig configures deterministic extraction of a battle SQLCipher database.
type ExtractConfig struct {
	Server    resourceapi.Server
	InputPath string
	OutputDir string
	Key       []byte
}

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

type tableRequest struct {
	provider  daoProvider
	db        *sql.DB
	kind      dbKind
	dbName    string
	tableName string
}

type jsonStreamWriter struct {
	bw    *bufio.Writer
	count int
}

// IsBattleDB reports whether filePath matches one of the known battle SQLCipher database names.
func IsBattleDB(filePath string) bool {
	_, ok := kindByPath(filePath)
	return ok
}

func kindByPath(filePath string) (dbKind, bool) {
	base := filepath.Base(filePath)
	ext := filepath.Ext(base)
	if !strings.EqualFold(ext, ".db") {
		return kindUnknown, false
	}
	switch strings.TrimSuffix(base, ext) + ".db" {
	case logicEffectFile:
		return kindLogicEffect, true
	case levelSkillFile:
		return kindLevelSkill, true
	case skillVisualFile:
		return kindSkillVisual, true
	default:
		return kindUnknown, false
	}
}

// Extract opens a battle SQLCipher database read-only, validates every table and row,
// and atomically writes deterministic JSON files into OutputDir/<dbStem>/.
func Extract(ctx context.Context, cfg ExtractConfig) error {
	kind, ok := kindByPath(cfg.InputPath)
	if !ok {
		return fmt.Errorf("%w: unrecognized battle database %q", ErrInvalidMetadata, filepath.Base(cfg.InputPath))
	}
	provider, err := providerForServer(cfg.Server)
	if err != nil {
		return err
	}

	db, err := openBattleDatabase(ctx, cfg.InputPath, cfg.Key)
	if err != nil {
		return err
	}

	session := &extractSession{
		provider: provider,
		db:       db,
		kind:     kind,
		dbName:   filepath.Base(cfg.InputPath),
	}
	extractErr := session.extractAll(ctx, cfg.OutputDir)
	closeErr := db.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("close battle database %s: %w", session.dbName, closeErr)
	}
	return nil
}

type extractSession struct {
	provider daoProvider
	db       *sql.DB
	kind     dbKind
	dbName   string
}

func (s *extractSession) extractAll(ctx context.Context, outputDir string) error {
	tables, err := listBattleTables(ctx, s.db, s.dbName)
	if err != nil {
		return err
	}

	folder := strings.TrimSuffix(s.dbName, filepath.Ext(s.dbName))
	if _, pathErr := atomicfile.ValidateRelativePath(folder); pathErr != nil {
		return fmt.Errorf("invalid battle output folder %q: %w", folder, pathErr)
	}

	outRoot, err := atomicfile.OpenRoot(outputDir)
	if err != nil {
		return fmt.Errorf("open output root: %w", err)
	}
	defer outRoot.Close()

	subRoot, err := atomicfile.OpenSubRoot(outRoot, folder)
	if err != nil {
		return fmt.Errorf("open battle output folder %q: %w", folder, err)
	}
	defer subRoot.Close()

	return s.streamTables(ctx, subRoot, tables)
}

func (s *extractSession) streamTables(ctx context.Context, subRoot *os.Root, tables []string) error {
	staged := make([]*atomicfile.Pending, 0, len(tables))
	defer func() {
		for _, p := range staged {
			_ = p.Abort()
		}
	}()

	for _, tableName := range tables {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("battle extraction canceled: %w", ctxErr)
		}
		destRel := strings.TrimSuffix(tableName, filepath.Ext(tableName)) + ".json"
		p, err := atomicfile.Create(subRoot, destRel)
		if err != nil {
			return fmt.Errorf("stage battle table %s.%s: %w", s.dbName, tableName, err)
		}
		staged = append(staged, p)

		req := tableRequest{
			provider:  s.provider,
			db:        s.db,
			kind:      s.kind,
			dbName:    s.dbName,
			tableName: tableName,
		}
		if err = extractBattleTable(ctx, req, p.File()); err != nil {
			return err
		}
		if closeErr := p.Close(); closeErr != nil {
			return fmt.Errorf("close staged battle table %s.%s: %w", s.dbName, tableName, closeErr)
		}
	}

	for _, p := range staged {
		if commitErr := p.Commit(); commitErr != nil {
			return fmt.Errorf("commit battle output %q: %w", p.TargetRelPath(), commitErr)
		}
	}
	return nil
}

func openBattleDatabase(ctx context.Context, inputPath string, key []byte) (*sql.DB, error) {
	if len(key) == 0 {
		return nil, ErrMissingKey
	}

	baseName := filepath.Base(inputPath)
	info, statErr := os.Stat(inputPath)
	if statErr != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}

	absPath, absErr := filepath.Abs(inputPath)
	if absErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}

	q := url.Values{}
	q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
	q.Set("_pragma_cipher_page_size", "4096")
	q.Set("mode", "ro")

	dsn := sqliteFileURI(absPath, q)

	db, openErr := sql.Open("sqlite3", dsn)
	if openErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}
	db.SetMaxOpenConns(1)

	var count int
	if verifyErr := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&count); verifyErr != nil {
		_ = db.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("battle database verify canceled: %w", ctxErr)
		}
		return nil, fmt.Errorf("%w: %s", ErrDBVerifyFailed, baseName)
	}

	return db, nil
}

func sqliteFileURI(absPath string, query url.Values) string {
	uriPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	return (&url.URL{
		Scheme:   "file",
		Path:     uriPath,
		RawQuery: query.Encode(),
	}).String()
}

func listBattleTables(ctx context.Context, db *sql.DB, dbName string) ([]string, error) {
	rows, err := db.QueryContext(
		ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("%w (%s): enumerate tables", ErrInvalidMetadata, dbName)
	}
	defer rows.Close()

	var tables []string
	seenStems := make(map[string]string)
	for rows.Next() {
		var name string
		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("%w (%s): scan table name", ErrInvalidMetadata, dbName)
		}
		if err = validateBattleTableName(name, seenStems, dbName); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("%w (%s): iterate tables", ErrInvalidMetadata, dbName)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoTables, dbName)
	}
	return tables, nil
}

func validateBattleTableName(name string, seenStems map[string]string, dbName string) error {
	if err := atomicfile.ValidateSingleComponent(name); err != nil {
		return fmt.Errorf("%w (%s): unsafe table name %q", ErrInvalidMetadata, dbName, name)
	}
	stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	if prev, dup := seenStems[stem]; dup {
		return fmt.Errorf(
			"%w (%s): output filename collision between tables %q and %q",
			ErrInvalidMetadata, dbName, prev, name,
		)
	}
	seenStems[stem] = name
	return nil
}

func validateBattleTableColumns(ctx context.Context, req tableRequest) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted.
	query := "PRAGMA table_info(" + quoteSQLiteIdent(req.tableName) + ")"
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%w (%s.%s): inspect columns", ErrInvalidMetadata, req.dbName, req.tableName)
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
			return fmt.Errorf("%w (%s.%s): scan column metadata", ErrInvalidMetadata, req.dbName, req.tableName)
		}
		if _, ok := expected[colName]; !ok {
			return fmt.Errorf(
				"%w (%s.%s): unexpected column %q",
				ErrInvalidMetadata, req.dbName, req.tableName, colName,
			)
		}
		if _, dup := seen[colName]; dup {
			return fmt.Errorf(
				"%w (%s.%s): duplicate column %q",
				ErrInvalidMetadata, req.dbName, req.tableName, colName,
			)
		}
		seen[colName] = struct{}{}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("%w (%s.%s): iterate column metadata", ErrInvalidMetadata, req.dbName, req.tableName)
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%w (%s.%s): missing required columns", ErrInvalidMetadata, req.dbName, req.tableName)
	}
	return nil
}

func expectedBattleColumns(kind dbKind) map[string]struct{} {
	switch kind {
	case kindLogicEffect:
		return map[string]struct{}{
			"GroupId": {},
			"Level":   {},
			"Bytes":   {},
		}
	case kindLevelSkill, kindSkillVisual:
		return map[string]struct{}{
			"Key":   {},
			"Bytes": {},
		}
	default:
		return nil
	}
}

func extractBattleTable(ctx context.Context, req tableRequest, dst io.Writer) error {
	if err := validateBattleTableColumns(ctx, req); err != nil {
		return err
	}

	writer := newJSONStreamWriter(dst)
	var err error
	switch req.kind {
	case kindLogicEffect:
		err = streamLogicEffectRows(ctx, req, writer)
	case kindLevelSkill, kindSkillVisual:
		err = streamKeyedSkillRows(ctx, req, writer)
	default:
		err = fmt.Errorf("%w (%s): unsupported battle database kind", ErrInvalidMetadata, req.dbName)
	}
	if err != nil {
		return err
	}
	if finishErr := writer.finish(); finishErr != nil {
		return fmt.Errorf("finish battle table %s.%s: %w", req.dbName, req.tableName, finishErr)
	}
	return nil
}

func streamLogicEffectRows(ctx context.Context, req tableRequest, writer *jsonStreamWriter) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted.
	query := `SELECT typeof("GroupId"), "GroupId", typeof("Level"), "Level", typeof("Bytes"), "Bytes" FROM ` +
		quoteSQLiteIdent(req.tableName) +
		` ORDER BY "GroupId" COLLATE BINARY ASC, "Level" ASC`
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%w (%s.%s): query failed", ErrInvalidMetadata, req.dbName, req.tableName)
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
				ErrDuplicateKey, req.dbName, req.tableName, id.groupID, id.level,
			)
		}
		hasPrev = true
		prev = id

		if writeErr := writer.writeItem(row); writeErr != nil {
			return fmt.Errorf(
				"write %s.%s[%s#%d]: %w",
				req.dbName, req.tableName, id.groupID, id.level, writeErr,
			)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("%w (%s.%s): row iteration failed", ErrInvalidRow, req.dbName, req.tableName)
	}
	return nil
}

func scanLogicEffectRow(rows *sql.Rows, req tableRequest) (logicEffectRow, logicEffectIdentity, error) {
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
			"%w (%s.%s): scan row", ErrInvalidRow, req.dbName, req.tableName,
		)
	}
	if groupType != "text" || !groupVal.Valid {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid GroupId storage type %q",
			ErrInvalidRow, req.dbName, req.tableName, groupType,
		)
	}
	if levelType != "integer" || !levelVal.Valid || levelVal.Int64 < math.MinInt32 || levelVal.Int64 > math.MaxInt32 {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid Level for GroupId=%q",
			ErrInvalidRow, req.dbName, req.tableName, groupVal.String,
		)
	}
	if bytesType != "blob" || len(blob) == 0 {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s): invalid Bytes blob for GroupId=%q Level=%d",
			ErrInvalidRow, req.dbName, req.tableName, groupVal.String, levelVal.Int64,
		)
	}

	level32 := int32(levelVal.Int64)
	decoded, decErr := req.provider.DecodeLogicEffect(blob)
	if decErr != nil {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"decode %s.%s[%s#%d]: %w",
			req.dbName, req.tableName, groupVal.String, level32, decErr,
		)
	}
	if idErr := verifyLogicEffectIdentity(decoded, groupVal.String, level32); idErr != nil {
		return logicEffectRow{}, logicEffectIdentity{}, fmt.Errorf(
			"%w (%s.%s[%s#%d]): %w",
			ErrIdentityMismatch, req.dbName, req.tableName, groupVal.String, level32, idErr,
		)
	}

	id := logicEffectIdentity{groupID: groupVal.String, level: level32}
	return logicEffectRow{
		GroupID: id.groupID,
		Level:   id.level,
		Data:    decoded,
	}, id, nil
}

func streamKeyedSkillRows(ctx context.Context, req tableRequest, writer *jsonStreamWriter) error {
	//nolint:gosec // tableName is enumerated from sqlite_master, validated, and quoted.
	query := `SELECT typeof("Key"), "Key", typeof("Bytes"), "Bytes" FROM ` +
		quoteSQLiteIdent(req.tableName) +
		` ORDER BY "Key" COLLATE BINARY ASC`
	rows, err := req.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%w (%s.%s): query failed", ErrInvalidMetadata, req.dbName, req.tableName)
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
			return fmt.Errorf("%w (%s.%s): Key=%q", ErrDuplicateKey, req.dbName, req.tableName, row.Key)
		}
		hasPrev = true
		prevKey = row.Key

		if writeErr := writer.writeItem(row); writeErr != nil {
			return fmt.Errorf("write %s.%s[%s]: %w", req.dbName, req.tableName, row.Key, writeErr)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("%w (%s.%s): row iteration failed", ErrInvalidRow, req.dbName, req.tableName)
	}
	return nil
}

func scanKeyedSkillRow(rows *sql.Rows, req tableRequest) (keyedSkillRow, error) {
	var (
		keyType   string
		keyVal    sql.NullString
		bytesType string
		blob      []byte
	)
	if err := rows.Scan(&keyType, &keyVal, &bytesType, &blob); err != nil {
		return keyedSkillRow{}, fmt.Errorf("%w (%s.%s): scan row", ErrInvalidRow, req.dbName, req.tableName)
	}
	if keyType != "text" || !keyVal.Valid {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s): invalid Key storage type %q",
			ErrInvalidRow, req.dbName, req.tableName, keyType,
		)
	}
	if bytesType != "blob" || len(blob) == 0 {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s): invalid Bytes blob for Key=%q",
			ErrInvalidRow, req.dbName, req.tableName, keyVal.String,
		)
	}

	decoded, decErr := decodeKeyedSkill(req.provider, req.kind, blob)
	if decErr != nil {
		return keyedSkillRow{}, fmt.Errorf("decode %s.%s[%s]: %w", req.dbName, req.tableName, keyVal.String, decErr)
	}
	if idErr := verifyKeyedSkillIdentity(decoded, req.kind, keyVal.String); idErr != nil {
		return keyedSkillRow{}, fmt.Errorf(
			"%w (%s.%s[%s]): %w",
			ErrIdentityMismatch, req.dbName, req.tableName, keyVal.String, idErr,
		)
	}

	return keyedSkillRow{
		Key:  keyVal.String,
		Data: decoded,
	}, nil
}

func decodeKeyedSkill(provider daoProvider, kind dbKind, blob []byte) (any, error) {
	switch kind {
	case kindLevelSkill:
		decoded, err := provider.DecodeSkillLogic(blob)
		if err != nil {
			return nil, fmt.Errorf("decode skill logic: %w", err)
		}
		return decoded, nil
	case kindSkillVisual:
		decoded, err := provider.DecodeSkillVisual(blob)
		if err != nil {
			return nil, fmt.Errorf("decode skill visual: %w", err)
		}
		return decoded, nil
	default:
		return nil, fmt.Errorf("%w: unsupported keyed battle database kind", ErrInvalidMetadata)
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

func verifyKeyedSkillIdentity(decoded any, kind dbKind, expectedKey string) error {
	sv, err := derefStruct(decoded)
	if err != nil {
		return err
	}
	var fieldName string
	switch kind {
	case kindLevelSkill:
		base := sv.FieldByName("SkillLogicDAOBase")
		if base.IsValid() && base.Kind() == reflect.Struct {
			sv = base
		}
		fieldName = "SkillDataKey"
	case kindSkillVisual:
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
		return reflect.Value{}, ErrNilPayload
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return reflect.Value{}, ErrNilPayload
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

func newJSONStreamWriter(w io.Writer) *jsonStreamWriter {
	return &jsonStreamWriter{
		bw: bufio.NewWriterSize(w, streamBufSize),
	}
}

func (w *jsonStreamWriter) writeItem(item any) error {
	encoded, err := json.MarshalIndent(item, battleItemPrefix, battleItemIndent)
	if err != nil {
		return fmt.Errorf("marshal battle row JSON: %w", err)
	}
	if w.count == 0 {
		if _, writeErr := w.bw.WriteString(battleJSONPrefix); writeErr != nil {
			return fmt.Errorf("write battle JSON prefix: %w", writeErr)
		}
	} else {
		if _, writeErr := w.bw.WriteString(battleItemSep); writeErr != nil {
			return fmt.Errorf("write battle JSON separator: %w", writeErr)
		}
	}
	if _, writeErr := w.bw.WriteString(battleItemPrefix); writeErr != nil {
		return fmt.Errorf("write battle item prefix: %w", writeErr)
	}
	if _, writeErr := w.bw.Write(encoded); writeErr != nil {
		return fmt.Errorf("write battle item JSON: %w", writeErr)
	}
	w.count++
	return nil
}

func (w *jsonStreamWriter) finish() error {
	if w.count == 0 {
		if _, err := w.bw.WriteString(battleEmptyJSON); err != nil {
			return fmt.Errorf("write empty battle JSON: %w", err)
		}
	} else {
		if _, err := w.bw.WriteString(battleJSONSuffix); err != nil {
			return fmt.Errorf("write battle JSON suffix: %w", err)
		}
	}
	if err := w.bw.Flush(); err != nil {
		return fmt.Errorf("flush battle JSON writer: %w", err)
	}
	return nil
}
