package exceldb

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/mutecomm/go-sqlcipher/v4" // sqlite3 driver with sqlcipher support.
)

func openDatabase(ctx context.Context, dbPath string, key []byte, readOnly bool) (*sql.DB, error) {
	baseName := filepath.Base(dbPath)
	info, statErr := os.Stat(dbPath)
	if statErr != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}

	absPath, absErr := filepath.Abs(dbPath)
	if absErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}

	q := url.Values{}
	if len(key) > 0 {
		q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
		q.Set("_pragma_cipher_page_size", "4096")
	}
	if readOnly {
		q.Set("mode", "ro")
	}

	dsn := sqliteFileURI(absPath, q)

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrDBOpenFailed, baseName)
	}
	db.SetMaxOpenConns(1)

	var count int
	if verifyErr := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&count); verifyErr != nil {
		_ = db.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("excel database verify canceled: %w", ctxErr)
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

func listUserTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(
		ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("query excel tables: %w", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var name string
		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("scan excel table name: %w", scanErr)
		}
		tables = append(tables, name)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("iterate excel tables: %w", rowsErr)
	}
	return tables, nil
}

func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
