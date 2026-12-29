package packer

import (
	"context"
	"crypto/md5" //nolint:gosec // MD5 is published by game catalogs for file metadata.
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/battle"
	"github.com/arisu-archive/assets-dumper/internal/exceldb"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// Request describes a base-preserving pack operation for an encrypted table ZIP
// (such as Excel.zip) or an ExcelDB SQLite/SQLCipher database.
//
// For encrypted ZIP archives, the ZipCrypto password is derived from the exact
// basename of BasePath, so OutputPath must keep the exact same filename (write
// to another directory to avoid overwriting BasePath in place).
type Request struct {
	Server     resourceapi.Server
	BasePath   string
	InputPath  string
	OutputPath string
	Key        []byte
}

// Result summarizes a completed pack operation and reports the final output digests
// for updater metadata tracking.
type Result struct {
	OutputPath string   `json:"output_path"`
	Modified   []string `json:"modified"`
	Unchanged  int      `json:"unchanged"`
	Size       int64    `json:"size"`
	CRC32      uint32   `json:"crc32"`
	CRC32Hex   string   `json:"crc32_hex"`
	MD5        string   `json:"md5"`
}

type fileDigest struct {
	size   int64
	crc32  uint32
	md5Hex string
}

// Pack applies edited JSON tables from req.InputPath onto a staged copy of
// req.BasePath, runs wire-level round-trip safety checks and post-write reopen
// verification, and atomically commits req.OutputPath. On any error, BasePath
// and OutputPath remain untouched.
func Pack(ctx context.Context, req Request) (Result, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{}, fmt.Errorf("pack canceled: %w", ctxErr)
	}
	if !req.Server.IsValid() {
		return Result{}, fmt.Errorf("%w: %s", resourceapi.ErrInvalidServer, req.Server)
	}
	if strings.TrimSpace(req.BasePath) == "" {
		return Result{}, fmt.Errorf("%w: base path is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.InputPath) == "" {
		return Result{}, fmt.Errorf("%w: input path is required", ErrInvalidRequest)
	}
	if err := validateOutputPath(req.OutputPath); err != nil {
		return Result{}, err
	}

	info, err := os.Stat(req.BasePath)
	if err != nil {
		return Result{}, fmt.Errorf("stat base path %q: %w", req.BasePath, err)
	}
	if info.IsDir() {
		return Result{}, fmt.Errorf("%w: base path %q is a directory", ErrUnsupportedBase, req.BasePath)
	}
	if battle.IsBattleDB(req.BasePath) {
		return Result{}, fmt.Errorf(
			"%w: battle database %q is read-only and cannot be packed",
			ErrUnsupportedBase, filepath.Base(req.BasePath),
		)
	}

	switch strings.ToLower(filepath.Ext(req.BasePath)) {
	case ".zip":
		return packZip(ctx, req)
	case ".db":
		return packExcelDB(ctx, req)
	default:
		return Result{}, fmt.Errorf(
			"%w: unsupported extension %q",
			ErrUnsupportedBase, filepath.Ext(req.BasePath),
		)
	}
}

func validateOutputPath(outputPath string) error {
	if strings.TrimSpace(outputPath) == "" {
		return fmt.Errorf("%w: output path is required", ErrInvalidRequest)
	}
	if strings.HasSuffix(outputPath, "/") || strings.HasSuffix(outputPath, string(os.PathSeparator)) {
		return fmt.Errorf("%w: %q", atomicfile.ErrTargetIsDirectory, outputPath)
	}
	if info, err := os.Stat(outputPath); err == nil && info.IsDir() {
		return fmt.Errorf("%w: %q", atomicfile.ErrTargetIsDirectory, outputPath)
	}
	if err := atomicfile.ValidateSingleComponent(filepath.Base(outputPath)); err != nil {
		return fmt.Errorf("invalid output file name %q: %w", outputPath, err)
	}
	return nil
}

func packExcelDB(ctx context.Context, req Request) (Result, error) {
	inputs, err := collectExcelDBInputs(req.InputPath)
	if err != nil {
		return Result{}, err
	}

	dbRes, err := exceldb.Pack(ctx, exceldb.PackRequest{
		Server:     req.Server,
		BasePath:   req.BasePath,
		OutputPath: req.OutputPath,
		Inputs:     inputs,
		Key:        req.Key,
	})
	if err != nil {
		if errors.Is(err, exceldb.ErrUnknownInputTable) {
			return Result{}, fmt.Errorf("%w: %w", ErrUnknownInput, err)
		}
		return Result{}, translateRoundTripError(err)
	}

	modified := dbRes.Modified
	if modified == nil {
		modified = []string{}
	}
	return Result{
		OutputPath: req.OutputPath,
		Modified:   modified,
		Unchanged:  dbRes.Unchanged,
		Size:       dbRes.Size,
		CRC32:      dbRes.CRC32,
		CRC32Hex:   fmt.Sprintf("%08x", dbRes.CRC32),
		MD5:        dbRes.MD5,
	}, nil
}

func collectExcelDBInputs(inputPath string) ([]exceldb.InputTable, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("stat input path %q: %w", inputPath, err)
	}
	if !info.IsDir() {
		data, readErr := os.ReadFile(inputPath)
		if readErr != nil {
			return nil, fmt.Errorf("read input file %q: %w", inputPath, readErr)
		}
		return []exceldb.InputTable{{Name: filepath.Base(inputPath), Data: data}}, nil
	}

	entries, err := os.ReadDir(inputPath)
	if err != nil {
		return nil, fmt.Errorf("read input directory %q: %w", inputPath, err)
	}
	inputs := make([]exceldb.InputTable, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			return nil, fmt.Errorf("%w: unexpected subdirectory %q in ExcelDB input", ErrUnknownInput, e.Name())
		}
		data, readErr := os.ReadFile(filepath.Join(inputPath, e.Name()))
		if readErr != nil {
			return nil, fmt.Errorf("read input file %q: %w", e.Name(), readErr)
		}
		inputs = append(inputs, exceldb.InputTable{Name: e.Name(), Data: data})
	}
	return inputs, nil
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

func copyFile(srcPath string, dst io.Writer) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open base file %q: %w", filepath.Base(srcPath), err)
	}
	defer src.Close()

	if _, copyErr := io.Copy(dst, src); copyErr != nil {
		return fmt.Errorf("copy base file %q: %w", filepath.Base(srcPath), copyErr)
	}
	return nil
}
