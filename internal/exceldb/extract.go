package exceldb

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	streamBufSize   = 64 * 1024
	excelEmptyJSON  = "{\n  \"data_list\": null\n}"
	excelJSONPrefix = "{\n  \"data_list\": [\n"
	excelJSONSuffix = "\n  ]\n}"
	excelItemPrefix = "    "
	excelItemIndent = "  "
	excelItemSep    = ",\n"
)

// ExtractConfig configures streaming JSON extraction from an ExcelDB database.
type ExtractConfig struct {
	Server    resourceapi.Server
	InputPath string
	OutputDir string
	Key       []byte
}

type plannedExtractTable struct {
	sqlName   string
	excelName string
	destRel   string
}

// Extract opens an ExcelDB SQLite or SQLCipher database once, streams each table's
// FlatBuffers rows to 2-space-indented JSON inside OutputDir/<dbStem>/, and closes
// the database cleanly without double-closing.
func Extract(ctx context.Context, cfg ExtractConfig) error {
	if !cfg.Server.IsValid() {
		return fmt.Errorf("%w: %s", table.ErrUnknownServer, cfg.Server)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("exceldb extraction canceled: %w", ctxErr)
	}

	db, err := openDatabase(ctx, cfg.InputPath, cfg.Key, true)
	if err != nil {
		return err
	}

	extractErr := extractFromDB(ctx, cfg, db)
	closeErr := db.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("close excel database %s: %w", filepath.Base(cfg.InputPath), closeErr)
	}
	return nil
}

func extractFromDB(ctx context.Context, cfg ExtractConfig, db *sql.DB) error {
	tableNames, err := listUserTables(ctx, db)
	if err != nil {
		return err
	}

	planned, err := planExtractTables(tableNames)
	if err != nil {
		return err
	}

	fileName := filepath.Base(cfg.InputPath)
	folder := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	if _, pathErr := atomicfile.ValidateRelativePath(folder); pathErr != nil {
		return fmt.Errorf("invalid output folder %q: %w", folder, pathErr)
	}

	outRoot, err := atomicfile.OpenRoot(cfg.OutputDir)
	if err != nil {
		return fmt.Errorf("open output root: %w", err)
	}
	defer outRoot.Close()

	subRoot, err := atomicfile.OpenSubRoot(outRoot, folder)
	if err != nil {
		return fmt.Errorf("open output folder %q: %w", folder, err)
	}
	defer subRoot.Close()

	session := &extractSession{
		server:  cfg.Server,
		db:      db,
		subRoot: subRoot,
	}
	return session.streamTables(ctx, planned)
}

type extractSession struct {
	server  resourceapi.Server
	db      *sql.DB
	subRoot *os.Root
}

func planExtractTables(tableNames []string) ([]plannedExtractTable, error) {
	planned := make([]plannedExtractTable, 0, len(tableNames))
	tracker := atomicfile.NewCollisionTracker(len(tableNames))

	for _, name := range tableNames {
		excelName := table.ExcelStructName(name)
		if err := atomicfile.ValidateSingleComponent(excelName); err != nil {
			return nil, fmt.Errorf("invalid excel table name %q: %w", name, err)
		}
		destRel := excelName + ".json"
		if err := tracker.Add(destRel, name); err != nil {
			return nil, fmt.Errorf("plan excel output for %q: %w", name, err)
		}
		planned = append(planned, plannedExtractTable{
			sqlName:   name,
			excelName: excelName,
			destRel:   destRel,
		})
	}
	return planned, nil
}

func (s *extractSession) streamTables(ctx context.Context, planned []plannedExtractTable) error {
	staged := make([]*atomicfile.Pending, 0, len(planned))
	defer func() {
		for _, p := range staged {
			_ = p.Abort()
		}
	}()

	for _, item := range planned {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("exceldb extraction canceled: %w", ctxErr)
		}
		p, err := atomicfile.Create(s.subRoot, item.destRel)
		if err != nil {
			return fmt.Errorf("stage excel output %q: %w", item.destRel, err)
		}
		staged = append(staged, p)

		if streamErr := s.streamTableJSON(ctx, item, p.File()); streamErr != nil {
			return streamErr
		}
		if closeErr := p.Close(); closeErr != nil {
			return fmt.Errorf("close staged excel output %q: %w", item.destRel, closeErr)
		}
	}

	for _, p := range staged {
		if commitErr := p.Commit(); commitErr != nil {
			return fmt.Errorf("commit excel output %q: %w", p.TargetRelPath(), commitErr)
		}
	}
	return nil
}

func (s *extractSession) streamTableJSON(ctx context.Context, item plannedExtractTable, w io.Writer) error {
	logging.FromContext(ctx).DebugContext(
		ctx,
		"Extracting ExcelDB table",
		"table", item.sqlName,
		"schema", item.excelName,
	)

	//nolint:gosec // item.sqlName comes from sqlite_master and is quoted via quoteSQLiteIdent.
	query := `SELECT "Bytes" FROM ` + quoteSQLiteIdent(item.sqlName)
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("query excel table %q: %w", item.sqlName, err)
	}
	defer rows.Close()

	_, lookupErr := table.LookupExcel(s.server, item.excelName)
	unknownSchema := errors.Is(lookupErr, table.ErrSchemaNotFound)
	if lookupErr != nil && !unknownSchema {
		return fmt.Errorf("lookup schema for %q: %w", item.excelName, lookupErr)
	}
	if unknownSchema {
		logging.FromContext(ctx).WarnContext(ctx, "ExcelDB table schema not found", "name", item.excelName)
	}

	jw := newExcelJSONWriter(w)
	for rows.Next() {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("exceldb extraction canceled: %w", ctxErr)
		}
		var blob []byte
		if scanErr := rows.Scan(&blob); scanErr != nil {
			return fmt.Errorf("scan row in %q: %w", item.sqlName, scanErr)
		}
		if unknownSchema {
			continue
		}
		dto, decErr := table.DecodeExcelRow(s.server, item.excelName, blob)
		if decErr != nil {
			return fmt.Errorf("decode row in %q: %w", item.sqlName, decErr)
		}
		if writeErr := jw.writeItem(dto); writeErr != nil {
			return fmt.Errorf("write row in %q: %w", item.sqlName, writeErr)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("iterate rows in %q: %w", item.sqlName, rowsErr)
	}
	if finishErr := jw.finish(); finishErr != nil {
		return fmt.Errorf("finish JSON for %q: %w", item.sqlName, finishErr)
	}
	return nil
}

type excelJSONWriter struct {
	bw    *bufio.Writer
	count int
}

func newExcelJSONWriter(w io.Writer) *excelJSONWriter {
	return &excelJSONWriter{
		bw: bufio.NewWriterSize(w, streamBufSize),
	}
}

func (w *excelJSONWriter) writeItem(item any) error {
	encoded, err := json.MarshalIndent(item, excelItemPrefix, excelItemIndent)
	if err != nil {
		return fmt.Errorf("marshal excel row JSON: %w", err)
	}
	if w.count == 0 {
		if _, writeErr := w.bw.WriteString(excelJSONPrefix); writeErr != nil {
			return fmt.Errorf("write JSON prefix: %w", writeErr)
		}
	} else {
		if _, writeErr := w.bw.WriteString(excelItemSep); writeErr != nil {
			return fmt.Errorf("write JSON separator: %w", writeErr)
		}
	}
	if _, writeErr := w.bw.WriteString(excelItemPrefix); writeErr != nil {
		return fmt.Errorf("write item indent: %w", writeErr)
	}
	if _, writeErr := w.bw.Write(encoded); writeErr != nil {
		return fmt.Errorf("write item JSON: %w", writeErr)
	}
	w.count++
	return nil
}

func (w *excelJSONWriter) finish() error {
	if w.count == 0 {
		if _, err := w.bw.WriteString(excelEmptyJSON); err != nil {
			return fmt.Errorf("write empty JSON: %w", err)
		}
	} else {
		if _, err := w.bw.WriteString(excelJSONSuffix); err != nil {
			return fmt.Errorf("write JSON suffix: %w", err)
		}
	}
	if err := w.bw.Flush(); err != nil {
		return fmt.Errorf("flush excel JSON writer: %w", err)
	}
	return nil
}
