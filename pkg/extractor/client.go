package extractor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/battle"
	"github.com/arisu-archive/assets-dumper/internal/exceldb"
	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/internal/rawdata"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// Client extracts decrypted assets from downloaded Blue Archive bundles and databases.
type Client interface {
	Extract(ctx context.Context, inputPath, outputPath string) error
}

// Option configures an extractor Client.
type Option func(*client)

// WithKey sets the SQLCipher database key for encrypted database extraction.
func WithKey(key []byte) Option {
	return func(c *client) {
		c.key = bytes.Clone(key)
	}
}

// WithCatalog enables catalog-driven streaming rawdata extraction using parsed TableCatalog archives.
func WithCatalog(archives []resourceapi.Archive) Option {
	return func(c *client) {
		c.hasCatalog = true
		c.catalog = resourceapi.CloneArchives(archives)
	}
}

type client struct {
	server     resourceapi.Server
	key        []byte
	hasCatalog bool
	catalog    []resourceapi.Archive
}

// New constructs an extractor Client for server with the given options.
func New(server resourceapi.Server, opts ...Option) Client {
	c := &client{server: server}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *client) Extract(ctx context.Context, inputPath, outputPath string) error {
	if !c.server.IsValid() {
		return fmt.Errorf("%w: %s", resourceapi.ErrInvalidServer, c.server)
	}
	if c.hasCatalog && len(c.key) > 0 {
		return ErrConflictingCatalogAndKey
	}
	if c.hasCatalog {
		err := rawdata.Extract(ctx, rawdata.ExtractConfig{
			Server:    c.server,
			Catalog:   c.catalog,
			InputPath: inputPath,
			OutputDir: outputPath,
		})
		if err != nil {
			return fmt.Errorf("extract rawdata: %w", err)
		}
		return nil
	}
	return c.extractLegacy(ctx, inputPath, outputPath)
}

func (c *client) extractLegacy(ctx context.Context, inputPath, outputPath string) error {
	files, isDir, err := collectFiles(inputPath)
	if err != nil {
		return fmt.Errorf("collect input files: %w", err)
	}

	for _, file := range files {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("extraction canceled: %w", ctxErr)
		}
		if err = c.extractFile(ctx, file, outputPath, isDir); err != nil {
			return err
		}
	}
	return nil
}

func (c *client) extractFile(ctx context.Context, file, outputPath string, isDir bool) error {
	if battle.IsBattleDB(file) {
		err := battle.Extract(ctx, battle.ExtractConfig{
			Server:    c.server,
			InputPath: file,
			OutputDir: outputPath,
			Key:       c.key,
		})
		if err != nil {
			return fmt.Errorf("extract battle database %q: %w", filepath.Base(file), err)
		}
		return nil
	}

	switch strings.ToLower(filepath.Ext(file)) {
	case ".zip":
		err := extractZip(ctx, c.server, file, outputPath)
		if err != nil {
			if isDir && errors.Is(err, ErrNestedPatchPack) {
				logging.FromContext(ctx).WarnContext(
					ctx,
					"skipping nested TablePatchPack; rerun with --catalog to extract rawdata",
					"file", file,
				)
				return nil
			}
			return fmt.Errorf("extract zip %q: %w", filepath.Base(file), err)
		}
		return nil
	case ".db":
		err := exceldb.Extract(ctx, exceldb.ExtractConfig{
			Server:    c.server,
			InputPath: file,
			OutputDir: outputPath,
			Key:       c.key,
		})
		if err != nil {
			return fmt.Errorf("extract excel database %q: %w", filepath.Base(file), err)
		}
		return nil
	default:
		logging.FromContext(ctx).WarnContext(ctx, "unsupported file format; skipping file", "file", file)
		return nil
	}
}

func collectFiles(inputPath string) ([]string, bool, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, false, fmt.Errorf("stat %q: %w", inputPath, err)
	}
	if !info.IsDir() {
		return []string{inputPath}, false, nil
	}

	var files []string
	walkErr := filepath.Walk(inputPath, func(p string, fi os.FileInfo, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if !fi.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if walkErr != nil {
		return nil, true, fmt.Errorf("walk directory %q: %w", inputPath, walkErr)
	}
	return files, true, nil
}
