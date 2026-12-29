package exceldb

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5" //nolint:gosec // MD5 is published by game catalogs for file metadata.
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

// InputTable represents a single edited ExcelDB JSON table supplied to Pack.
type InputTable struct {
	Name string
	Data []byte
}

// PackRequest configures a base-preserving ExcelDB.db update.
type PackRequest struct {
	Server     resourceapi.Server
	BasePath   string
	OutputPath string
	Inputs     []InputTable
	Key        []byte
}

// PackResult summarizes the packed ExcelDB.db output and its digests.
type PackResult struct {
	Modified  []string
	Unchanged int
	Size      int64
	CRC32     uint32
	MD5       string
}

type tableColumn struct {
	name string
	pk   int
}

type tableMeta struct {
	sqlName   string
	excelName string
	hasRowID  bool
	keyCols   []tableColumn
	pkCols    []tableColumn
}

type dbRow struct {
	rowID  int64
	pkVals []any
	bytes  []byte
}

type rowUpdate struct {
	index    int
	rowID    int64
	pkVals   []any
	newBytes []byte
}

type tableUpdatePlan struct {
	meta    tableMeta
	updates []rowUpdate
}

type matchedInput struct {
	sqlName   string
	excelName string
	data      []byte
}

type fileDigest struct {
	size   int64
	crc32  uint32
	md5Hex string
}

// Pack applies edited JSON rows onto an atomic staged copy of req.BasePath,
// verifies wire-level round-trip safety and key-column immutability before
// writing, reopens and verifies the staged database before committing, and
// leaves req.BasePath untouched on any failure.
func Pack(ctx context.Context, req PackRequest) (PackResult, error) {
	if err := validatePackRequest(ctx, req); err != nil {
		return PackResult{}, err
	}

	plans, totalTables, err := planAllUpdates(ctx, req)
	if err != nil {
		return PackResult{}, err
	}

	digest, err := writeAndVerifyStagedDB(ctx, req, plans)
	if err != nil {
		return PackResult{}, err
	}

	modified := make([]string, 0, len(plans))
	for _, p := range plans {
		modified = append(modified, p.meta.excelName)
	}
	slices.Sort(modified)

	return PackResult{
		Modified:  modified,
		Unchanged: totalTables - len(modified),
		Size:      digest.size,
		CRC32:     digest.crc32,
		MD5:       digest.md5Hex,
	}, nil
}

func validatePackRequest(ctx context.Context, req PackRequest) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("exceldb pack canceled: %w", ctxErr)
	}
	if !req.Server.IsValid() {
		return fmt.Errorf("%w: %s", table.ErrUnknownServer, req.Server)
	}
	if req.OutputPath == "" {
		return fmt.Errorf("%w: empty output path", atomicfile.ErrUnsafePath)
	}
	if strings.HasSuffix(req.OutputPath, "/") || strings.HasSuffix(req.OutputPath, string(os.PathSeparator)) {
		return fmt.Errorf("%w: %q", atomicfile.ErrTargetIsDirectory, req.OutputPath)
	}
	if info, statErr := os.Stat(req.OutputPath); statErr == nil && info.IsDir() {
		return fmt.Errorf("%w: %q", atomicfile.ErrTargetIsDirectory, req.OutputPath)
	}
	base := filepath.Base(req.OutputPath)
	if err := atomicfile.ValidateSingleComponent(base); err != nil {
		return fmt.Errorf("invalid output file name %q: %w", req.OutputPath, err)
	}
	return nil
}

func planAllUpdates(ctx context.Context, req PackRequest) ([]tableUpdatePlan, int, error) {
	baseDB, err := openDatabase(ctx, req.BasePath, req.Key, true)
	if err != nil {
		return nil, 0, err
	}
	defer baseDB.Close()

	allTables, err := listUserTables(ctx, baseDB)
	if err != nil {
		return nil, 0, err
	}

	matched, err := matchInputsToTables(allTables, req.Inputs)
	if err != nil {
		return nil, 0, err
	}

	plans := make([]tableUpdatePlan, 0, len(matched))
	for _, m := range matched {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, 0, fmt.Errorf("exceldb pack canceled: %w", ctxErr)
		}
		plan, modified, planErr := planTableUpdates(ctx, req.Server, baseDB, m)
		if planErr != nil {
			return nil, 0, planErr
		}
		if modified {
			plans = append(plans, plan)
		}
	}
	return plans, len(allTables), nil
}

func matchInputsToTables(allTables []string, inputs []InputTable) ([]matchedInput, error) {
	byLower := make(map[string]struct {
		sqlName   string
		excelName string
	}, len(allTables))
	tableTracker := atomicfile.NewCollisionTracker(len(allTables))
	for _, tbl := range allTables {
		excelName := table.ExcelStructName(tbl)
		if colErr := tableTracker.Add(excelName+".json", tbl); colErr != nil {
			return nil, fmt.Errorf("base database table collision: %w", colErr)
		}
		byLower[strings.ToLower(excelName)] = struct {
			sqlName   string
			excelName string
		}{sqlName: tbl, excelName: excelName}
	}

	tracker := atomicfile.NewCollisionTracker(len(inputs))
	matched := make([]matchedInput, 0, len(inputs))
	for _, inp := range inputs {
		stem := strings.TrimSuffix(inp.Name, filepath.Ext(inp.Name))
		entry, ok := byLower[strings.ToLower(stem)]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownInputTable, inp.Name)
		}
		if err := tracker.Add(entry.excelName+".json", inp.Name); err != nil {
			return nil, fmt.Errorf("duplicate exceldb input %q: %w", inp.Name, err)
		}
		matched = append(matched, matchedInput{
			sqlName:   entry.sqlName,
			excelName: entry.excelName,
			data:      inp.Data,
		})
	}
	return matched, nil
}

func planTableUpdates(
	ctx context.Context,
	server resourceapi.Server,
	db *sql.DB,
	inp matchedInput,
) (tableUpdatePlan, bool, error) {
	editedRows, err := parseDataListDocument(inp.data)
	if err != nil {
		return tableUpdatePlan{}, false, fmt.Errorf("table %q: %w", inp.excelName, err)
	}

	meta, err := inspectTableMeta(ctx, db, inp.sqlName, inp.excelName)
	if err != nil {
		return tableUpdatePlan{}, false, err
	}

	origRows, err := readTableRows(ctx, db, meta)
	if err != nil {
		return tableUpdatePlan{}, false, err
	}

	_, lookupErr := table.LookupExcel(server, inp.excelName)
	if errors.Is(lookupErr, table.ErrSchemaNotFound) {
		if len(editedRows) == 0 {
			return tableUpdatePlan{}, false, nil
		}
		return tableUpdatePlan{}, false, fmt.Errorf("table %q: %w", inp.excelName, lookupErr)
	}
	if lookupErr != nil {
		return tableUpdatePlan{}, false, fmt.Errorf("table %q: %w", inp.excelName, lookupErr)
	}

	if len(editedRows) != len(origRows) {
		return tableUpdatePlan{}, false, fmt.Errorf(
			"%w: table %q has %d base rows, got %d input rows (adding or deleting rows is unsupported)",
			ErrRowCountMismatch, inp.excelName, len(origRows), len(editedRows),
		)
	}

	diffIndices, origDTOs, err := diffTableRows(server, inp.excelName, origRows, editedRows)
	if err != nil {
		return tableUpdatePlan{}, false, err
	}
	if len(diffIndices) == 0 {
		return tableUpdatePlan{}, false, nil
	}
	if idErr := verifyUniqueRowIdentities(meta, origDTOs); idErr != nil {
		return tableUpdatePlan{}, false, idErr
	}

	for i, row := range origRows {
		if rtErr := table.VerifyExcelRowRoundTrip(server, inp.excelName, row.bytes); rtErr != nil {
			return tableUpdatePlan{}, false, fmt.Errorf("table %q row %d: %w", inp.excelName, i, rtErr)
		}
	}

	updates, err := buildRowUpdates(rowUpdateBuildArgs{
		server:      server,
		meta:        meta,
		origRows:    origRows,
		origDTOs:    origDTOs,
		editedRows:  editedRows,
		diffIndices: diffIndices,
	})
	if err != nil {
		return tableUpdatePlan{}, false, err
	}
	return tableUpdatePlan{meta: meta, updates: updates}, true, nil
}

type rowUpdateBuildArgs struct {
	server      resourceapi.Server
	meta        tableMeta
	origRows    []dbRow
	origDTOs    []fbsutils.FlatData
	editedRows  []json.RawMessage
	diffIndices []int
}

func diffTableRows(
	server resourceapi.Server,
	excelName string,
	origRows []dbRow,
	editedRows []json.RawMessage,
) ([]int, []fbsutils.FlatData, error) {
	origDTOs := make([]fbsutils.FlatData, len(origRows))
	var diffIndices []int

	for i, row := range origRows {
		dto, decErr := table.DecodeExcelRow(server, excelName, row.bytes)
		if decErr != nil {
			return nil, nil, fmt.Errorf("decode base table %q row %d: %w", excelName, i, decErr)
		}
		origDTOs[i] = dto

		origJSON, mErr := json.Marshal(dto)
		if mErr != nil {
			return nil, nil, fmt.Errorf("marshal base table %q row %d: %w", excelName, i, mErr)
		}
		equal, eqErr := JSONSemanticallyEqual(origJSON, editedRows[i])
		if eqErr != nil {
			return nil, nil, fmt.Errorf("invalid JSON in table %q row %d: %w", excelName, i, eqErr)
		}
		if !equal {
			diffIndices = append(diffIndices, i)
		}
	}
	return diffIndices, origDTOs, nil
}

func buildRowUpdates(args rowUpdateBuildArgs) ([]rowUpdate, error) {
	updates := make([]rowUpdate, 0, len(args.diffIndices))
	for _, idx := range args.diffIndices {
		newBytes, encErr := table.EncodeExcelRowFromJSON(args.server, args.meta.excelName, args.editedRows[idx])
		if encErr != nil {
			return nil, fmt.Errorf("encode table %q row %d: %w", args.meta.excelName, idx, encErr)
		}
		if rtErr := table.VerifyExcelRowRoundTrip(args.server, args.meta.excelName, newBytes); rtErr != nil {
			return nil, fmt.Errorf("edited table %q row %d: %w", args.meta.excelName, idx, rtErr)
		}
		editedDTO, decErr := table.DecodeExcelRow(args.server, args.meta.excelName, newBytes)
		if decErr != nil {
			return nil, fmt.Errorf("re-decode table %q row %d: %w", args.meta.excelName, idx, decErr)
		}
		if keyErr := verifyKeyColumnsUnchanged(args.meta, idx, args.origDTOs[idx], editedDTO); keyErr != nil {
			return nil, keyErr
		}
		updates = append(updates, rowUpdate{
			index:    idx,
			rowID:    args.origRows[idx].rowID,
			pkVals:   args.origRows[idx].pkVals,
			newBytes: newBytes,
		})
	}
	return updates, nil
}

func verifyUniqueRowIdentities(meta tableMeta, origDTOs []fbsutils.FlatData) error {
	if len(meta.keyCols) == 0 {
		return fmt.Errorf(
			"%w: table %q has no SQL key columns to verify row identity",
			ErrPrimaryKeyModified, meta.excelName,
		)
	}

	seen := make(map[string]int, len(origDTOs))
	tuple := make([]any, len(meta.keyCols))
	for rowIdx, dto := range origDTOs {
		for colIdx, col := range meta.keyCols {
			val, ok := lookupDTOFieldValue(dto, col.name)
			if !ok {
				return fmt.Errorf(
					"%w: table %q column %q cannot be mapped to DTO field",
					ErrPrimaryKeyModified, meta.excelName, col.name,
				)
			}
			tuple[colIdx] = val
		}
		keyBytes, err := json.Marshal(tuple)
		if err != nil {
			return fmt.Errorf("encode key tuple for table %q row %d: %w", meta.excelName, rowIdx, err)
		}
		keyStr := string(keyBytes)
		if prevIdx, dup := seen[keyStr]; dup {
			return fmt.Errorf(
				"%w: table %q has ambiguous row identity (rows %d and %d share identical key columns)",
				ErrPrimaryKeyModified, meta.excelName, prevIdx, rowIdx,
			)
		}
		seen[keyStr] = rowIdx
	}
	return nil
}

func verifyKeyColumnsUnchanged(meta tableMeta, rowIdx int, origDTO, editedDTO fbsutils.FlatData) error {
	for _, col := range meta.keyCols {
		origVal, okOrig := lookupDTOFieldValue(origDTO, col.name)
		editedVal, okEdited := lookupDTOFieldValue(editedDTO, col.name)
		if !okOrig || !okEdited {
			return fmt.Errorf(
				"%w: table %q column %q cannot be mapped to DTO field",
				ErrPrimaryKeyModified, meta.excelName, col.name,
			)
		}
		if !reflect.DeepEqual(origVal, editedVal) {
			return fmt.Errorf(
				"%w: table %q row %d column %q changed from %v to %v",
				ErrPrimaryKeyModified, meta.excelName, rowIdx, col.name, origVal, editedVal,
			)
		}
	}
	return nil
}

func lookupDTOFieldValue(dto any, colName string) (any, bool) {
	rv := reflect.ValueOf(dto)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, false
	}

	target := normalizeFieldName(colName)
	typ := rv.Type()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		if normalizeFieldName(f.Name) == target {
			return rv.Field(i).Interface(), true
		}
		if tag := f.Tag.Get("json"); tag != "" {
			name, _, _ := strings.Cut(tag, ",")
			if name != "" && name != "-" && normalizeFieldName(name) == target {
				return rv.Field(i).Interface(), true
			}
		}
	}
	return nil, false
}

func normalizeFieldName(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "_", ""))
}

func inspectTableMeta(ctx context.Context, db *sql.DB, sqlName, excelName string) (tableMeta, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteSQLiteIdent(sqlName)+")")
	if err != nil {
		return tableMeta{}, fmt.Errorf("%w (%s): inspect columns: %w", ErrInvalidTable, sqlName, err)
	}
	defer rows.Close()

	meta := tableMeta{
		sqlName:   sqlName,
		excelName: excelName,
	}
	hasBytes := false
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); scanErr != nil {
			return tableMeta{}, fmt.Errorf("%w (%s): scan column info: %w", ErrInvalidTable, sqlName, scanErr)
		}
		if name == "Bytes" {
			hasBytes = true
			continue
		}
		col := tableColumn{name: name, pk: pk}
		meta.keyCols = append(meta.keyCols, col)
		if pk > 0 {
			meta.pkCols = append(meta.pkCols, col)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return tableMeta{}, fmt.Errorf("%w (%s): iterate column info: %w", ErrInvalidTable, sqlName, rowsErr)
	}
	if !hasBytes {
		return tableMeta{}, fmt.Errorf("%w (%s): missing Bytes column", ErrInvalidTable, sqlName)
	}

	slices.SortFunc(meta.pkCols, func(a, b tableColumn) int {
		return cmp.Compare(a.pk, b.pk)
	})
	meta.hasRowID = tableHasRowID(ctx, db, sqlName)
	if !meta.hasRowID && len(meta.pkCols) == 0 {
		return tableMeta{}, fmt.Errorf("%w (%s): table lacks rowid and primary key", ErrInvalidTable, sqlName)
	}
	return meta, nil
}

func tableHasRowID(ctx context.Context, db *sql.DB, sqlName string) bool {
	//nolint:gosec // sqlName comes from sqlite_master and is quoted via quoteSQLiteIdent.
	rows, err := db.QueryContext(ctx, "SELECT rowid FROM "+quoteSQLiteIdent(sqlName)+" LIMIT 0")
	if err != nil {
		return false
	}
	defer rows.Close()
	return rows.Err() == nil
}

func readTableRows(ctx context.Context, db *sql.DB, meta tableMeta) ([]dbRow, error) {
	if meta.hasRowID {
		return readRowIDTableRows(ctx, db, meta.sqlName)
	}
	return readPKTableRows(ctx, db, meta)
}

func readRowIDTableRows(ctx context.Context, db *sql.DB, sqlName string) ([]dbRow, error) {
	//nolint:gosec // sqlName comes from sqlite_master and is quoted via quoteSQLiteIdent.
	rows, err := db.QueryContext(ctx, `SELECT rowid, "Bytes" FROM `+quoteSQLiteIdent(sqlName))
	if err != nil {
		return nil, fmt.Errorf("query rows from %q: %w", sqlName, err)
	}
	defer rows.Close()

	var result []dbRow
	for rows.Next() {
		var (
			rid  int64
			blob []byte
		)
		if scanErr := rows.Scan(&rid, &blob); scanErr != nil {
			return nil, fmt.Errorf("scan row from %q: %w", sqlName, scanErr)
		}
		result = append(result, dbRow{
			rowID: rid,
			bytes: bytes.Clone(blob),
		})
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("iterate rows from %q: %w", sqlName, rowsErr)
	}
	return result, nil
}

func readPKTableRows(ctx context.Context, db *sql.DB, meta tableMeta) ([]dbRow, error) {
	cols := make([]string, 0, len(meta.pkCols)+1)
	cols = append(cols, `"Bytes"`)
	for _, pk := range meta.pkCols {
		cols = append(cols, quoteSQLiteIdent(pk.name))
	}
	//nolint:gosec // Identifiers come from sqlite_master/PRAGMA table_info and are quoted.
	query := "SELECT " + strings.Join(cols, ", ") + " FROM " + quoteSQLiteIdent(meta.sqlName)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("query without-rowid table %q: %w", meta.sqlName, err)
	}
	defer rows.Close()

	var result []dbRow
	for rows.Next() {
		var blob []byte
		pkVals := make([]any, len(meta.pkCols))
		dest := make([]any, 0, len(meta.pkCols)+1)
		dest = append(dest, &blob)
		for i := range pkVals {
			dest = append(dest, &pkVals[i])
		}
		if scanErr := rows.Scan(dest...); scanErr != nil {
			return nil, fmt.Errorf("scan without-rowid table %q: %w", meta.sqlName, scanErr)
		}
		result = append(result, dbRow{
			pkVals: pkVals,
			bytes:  bytes.Clone(blob),
		})
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("iterate without-rowid table %q: %w", meta.sqlName, rowsErr)
	}
	return result, nil
}

func writeAndVerifyStagedDB(
	ctx context.Context,
	req PackRequest,
	plans []tableUpdatePlan,
) (fileDigest, error) {
	outDir := filepath.Dir(req.OutputPath)
	outBase := filepath.Base(req.OutputPath)

	outRoot, err := atomicfile.OpenRoot(outDir)
	if err != nil {
		return fileDigest{}, fmt.Errorf("open output root: %w", err)
	}
	defer outRoot.Close()

	pending, err := atomicfile.Create(outRoot, outBase)
	if err != nil {
		return fileDigest{}, fmt.Errorf("stage output database: %w", err)
	}
	defer func() {
		_ = pending.Abort()
	}()

	if copyErr := copyFileToWriter(req.BasePath, pending.File()); copyErr != nil {
		return fileDigest{}, copyErr
	}
	if closeErr := pending.Close(); closeErr != nil {
		return fileDigest{}, fmt.Errorf("close staged copy: %w", closeErr)
	}

	stagedPath := filepath.Join(outDir, pending.TempRelPath())
	if len(plans) > 0 {
		if applyErr := applyUpdatesToStagedDB(ctx, stagedPath, req.Key, plans); applyErr != nil {
			return fileDigest{}, applyErr
		}
		if verifyErr := verifyStagedDB(ctx, stagedPath, req, plans); verifyErr != nil {
			return fileDigest{}, verifyErr
		}
	}

	digest, err := hashFile(stagedPath)
	if err != nil {
		return fileDigest{}, err
	}
	if commitErr := pending.Commit(); commitErr != nil {
		return fileDigest{}, fmt.Errorf("commit packed database: %w", commitErr)
	}
	return digest, nil
}

func copyFileToWriter(srcPath string, dst io.Writer) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open base database %q: %w", filepath.Base(srcPath), err)
	}
	defer src.Close()

	if _, copyErr := io.Copy(dst, src); copyErr != nil {
		return fmt.Errorf("copy base database %q: %w", filepath.Base(srcPath), copyErr)
	}
	return nil
}

func applyUpdatesToStagedDB(
	ctx context.Context,
	stagedPath string,
	key []byte,
	plans []tableUpdatePlan,
) error {
	db, err := openDatabase(ctx, stagedPath, key, false)
	if err != nil {
		return err
	}

	applyErr := applyUpdatesTx(ctx, db, plans)
	closeErr := db.Close()
	if applyErr != nil {
		return applyErr
	}
	if closeErr != nil {
		return fmt.Errorf("close updated staged database: %w", closeErr)
	}
	return nil
}

func applyUpdatesTx(ctx context.Context, db *sql.DB, plans []tableUpdatePlan) error {
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = MEMORY"); err != nil {
		return fmt.Errorf("configure staged database journal mode: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	for _, plan := range plans {
		if updErr := execTableUpdates(ctx, tx, plan); updErr != nil {
			return updErr
		}
	}

	if commitErr := tx.Commit(); commitErr != nil {
		return fmt.Errorf("commit update transaction: %w", commitErr)
	}
	return nil
}

func execTableUpdates(ctx context.Context, tx *sql.Tx, plan tableUpdatePlan) error {
	stmtSQL := buildUpdateStatement(plan.meta)
	stmt, err := tx.PrepareContext(ctx, stmtSQL)
	if err != nil {
		return fmt.Errorf("prepare update for %q: %w", plan.meta.sqlName, err)
	}
	defer stmt.Close()

	for _, u := range plan.updates {
		var args []any
		if plan.meta.hasRowID {
			args = []any{u.newBytes, u.rowID}
		} else {
			args = make([]any, 0, len(u.pkVals)+1)
			args = append(args, u.newBytes)
			args = append(args, u.pkVals...)
		}
		res, execErr := stmt.ExecContext(ctx, args...)
		if execErr != nil {
			return fmt.Errorf("update %q row %d: %w", plan.meta.excelName, u.index, execErr)
		}
		affected, affErr := res.RowsAffected()
		if affErr != nil {
			return fmt.Errorf("check rows affected for %q row %d: %w", plan.meta.excelName, u.index, affErr)
		}
		if affected != 1 {
			return fmt.Errorf(
				"%w: expected 1 updated row for %q row %d, got %d",
				ErrIntegrityCheckFailed, plan.meta.excelName, u.index, affected,
			)
		}
	}
	return nil
}

func buildUpdateStatement(meta tableMeta) string {
	tbl := quoteSQLiteIdent(meta.sqlName)
	if meta.hasRowID {
		return `UPDATE ` + tbl + ` SET "Bytes" = ? WHERE rowid = ?`
	}
	conds := make([]string, len(meta.pkCols))
	for i, pk := range meta.pkCols {
		conds[i] = quoteSQLiteIdent(pk.name) + " = ?"
	}
	return `UPDATE ` + tbl + ` SET "Bytes" = ? WHERE ` + strings.Join(conds, " AND ")
}

func verifyStagedDB(ctx context.Context, stagedPath string, req PackRequest, plans []tableUpdatePlan) error {
	db, err := openDatabase(ctx, stagedPath, req.Key, true)
	if err != nil {
		return fmt.Errorf("%w: reopen staged database: %w", ErrIntegrityCheckFailed, err)
	}
	defer db.Close()

	var checkResult string
	if checkErr := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&checkResult); checkErr != nil {
		return fmt.Errorf("%w: pragma integrity_check: %w", ErrIntegrityCheckFailed, checkErr)
	}
	if checkResult != "ok" {
		return fmt.Errorf("%w: pragma integrity_check returned %q", ErrIntegrityCheckFailed, checkResult)
	}

	for _, plan := range plans {
		rows, readErr := readTableRows(ctx, db, plan.meta)
		if readErr != nil {
			return fmt.Errorf("%w: read back %q: %w", ErrIntegrityCheckFailed, plan.meta.excelName, readErr)
		}
		for _, u := range plan.updates {
			if u.index >= len(rows) || !bytes.Equal(rows[u.index].bytes, u.newBytes) {
				return fmt.Errorf(
					"%w: table %q row %d bytes did not persist",
					ErrIntegrityCheckFailed, plan.meta.excelName, u.index,
				)
			}
			if _, decErr := table.DecodeExcelRow(req.Server, plan.meta.excelName, rows[u.index].bytes); decErr != nil {
				return fmt.Errorf(
					"%w: decode persisted %q row %d: %w",
					ErrIntegrityCheckFailed, plan.meta.excelName, u.index, decErr,
				)
			}
		}
	}
	return nil
}

func hashFile(filePath string) (fileDigest, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return fileDigest{}, fmt.Errorf("open file for digest: %w", err)
	}
	defer f.Close()

	crcHash := crc32.NewIEEE()
	md5Hash := md5.New() //nolint:gosec // MD5 is published by game catalogs for file metadata.
	n, copyErr := io.Copy(io.MultiWriter(crcHash, md5Hash), f)
	if copyErr != nil {
		return fileDigest{}, fmt.Errorf("hash packed file: %w", copyErr)
	}
	return fileDigest{
		size:   n,
		crc32:  crcHash.Sum32(),
		md5Hex: hex.EncodeToString(md5Hash.Sum(nil)),
	}, nil
}
