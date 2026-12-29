package packer

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/exceldb"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

type zipEntryReplacement struct {
	name     string
	newPlain []byte
}

type zipBaseIndex struct {
	byExtractLower map[string]*zip.File
	nonDirCount    int
}

type matchedZipInput struct {
	baseFile *zip.File
	filePath string
}

type zipPackContext struct {
	server       resourceapi.Server
	basePath     string
	outputPath   string
	password     []byte
	baseReader   *zip.Reader
	baseCloser   *baseZipCloser
	replacements map[string]zipEntryReplacement
}

type baseZipCloser struct {
	reader *zip.ReadCloser
	name   string
	closed bool
}

func (b *baseZipCloser) Close() error {
	if b.closed || b.reader == nil {
		return nil
	}
	b.closed = true
	if err := b.reader.Close(); err != nil {
		return fmt.Errorf("close base zip %q: %w", b.name, err)
	}
	return nil
}

func formatExampleOutputPath(baseName string) string {
	quotedBase := strconv.Quote(baseName)
	safeBase := quotedBase[1 : len(quotedBase)-1]
	return fmt.Sprintf(`"out%c%s"`, os.PathSeparator, safeBase)
}

func packZip(ctx context.Context, req Request) (Result, error) {
	baseName := filepath.Base(req.BasePath)
	baseZR, err := zip.OpenReader(req.BasePath)
	if err != nil {
		return Result{}, fmt.Errorf("open base zip %q: %w: %w", baseName, ErrZipIntegrity, err)
	}
	baseCloser := &baseZipCloser{
		reader: baseZR,
		name:   baseName,
	}
	defer func() {
		_ = baseCloser.Close()
	}()

	if archive.IsNestedPatchPack(req.BasePath, &baseZR.Reader) {
		return Result{}, fmt.Errorf(
			"%w: nested TablePatchPack %q cannot be packed",
			ErrUnsupportedBase, baseName,
		)
	}

	outName := filepath.Base(req.OutputPath)
	if outName != baseName {
		return Result{}, fmt.Errorf(
			"%w: output filename %q must match base filename %q because ZipCrypto keys are derived from "+
				"the archive basename (write to a different directory using the same filename, e.g. %s)",
			ErrInvalidRequest, outName, baseName, formatExampleOutputPath(baseName),
		)
	}

	baseIdx, err := indexBaseZip(baseName, baseZR.File)
	if err != nil {
		return Result{}, err
	}

	matched, err := matchZipInputs(req.InputPath, baseIdx)
	if err != nil {
		return Result{}, err
	}

	password := fbsutils.CreateZipPassword(filepath.Base(req.BasePath))
	replacements, err := planZipReplacements(ctx, req.Server, password, matched)
	if err != nil {
		return Result{}, err
	}

	packCtx := zipPackContext{
		server:       req.Server,
		basePath:     req.BasePath,
		outputPath:   req.OutputPath,
		password:     password,
		baseReader:   &baseZR.Reader,
		baseCloser:   baseCloser,
		replacements: replacements,
	}
	digest, err := writeAndVerifyStagedZip(ctx, packCtx)
	if err != nil {
		return Result{}, err
	}

	modified := make([]string, 0, len(replacements))
	for name := range replacements {
		modified = append(modified, name)
	}
	slices.Sort(modified)

	return Result{
		OutputPath: req.OutputPath,
		Modified:   modified,
		Unchanged:  baseIdx.nonDirCount - len(modified),
		Size:       digest.size,
		CRC32:      digest.crc32,
		CRC32Hex:   fmt.Sprintf("%08x", digest.crc32),
		MD5:        digest.md5Hex,
	}, nil
}

func indexBaseZip(baseName string, files []*zip.File) (zipBaseIndex, error) {
	idx := zipBaseIndex{
		byExtractLower: make(map[string]*zip.File, len(files)),
	}
	tracker := atomicfile.NewCollisionTracker(len(files))

	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanRel, pathErr := atomicfile.ValidateRelativePath(f.Name)
		if pathErr != nil {
			return zipBaseIndex{}, fmt.Errorf("invalid base zip entry in %s: %w", baseName, pathErr)
		}
		extractRel := strings.TrimSuffix(cleanRel, path.Ext(cleanRel)) + ".json"
		if colErr := tracker.Add(extractRel, f.Name); colErr != nil {
			return zipBaseIndex{}, fmt.Errorf("base zip %s: %w", baseName, colErr)
		}
		idx.byExtractLower[strings.ToLower(extractRel)] = f
		idx.nonDirCount++
	}
	return idx, nil
}

func matchZipInputs(inputPath string, idx zipBaseIndex) ([]matchedZipInput, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("stat input path %q: %w", inputPath, err)
	}
	if !info.IsDir() {
		key := strings.ToLower(filepath.Base(inputPath))
		f, ok := idx.byExtractLower[key]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownInput, filepath.Base(inputPath))
		}
		return []matchedZipInput{{baseFile: f, filePath: inputPath}}, nil
	}

	var matched []matchedZipInput
	tracker := atomicfile.NewCollisionTracker(len(idx.byExtractLower))
	walkErr := filepath.Walk(inputPath, func(p string, fi os.FileInfo, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if fi.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(inputPath, p)
		if relErr != nil {
			return fmt.Errorf("relative path for %q: %w", p, relErr)
		}
		relSlash := filepath.ToSlash(rel)
		if colErr := tracker.Add(relSlash, relSlash); colErr != nil {
			return fmt.Errorf("duplicate zip input: %w", colErr)
		}
		f, ok := idx.byExtractLower[strings.ToLower(relSlash)]
		if !ok {
			return fmt.Errorf("%w: %q", ErrUnknownInput, relSlash)
		}
		matched = append(matched, matchedZipInput{baseFile: f, filePath: p})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("walk input directory %q: %w", inputPath, walkErr)
	}
	return matched, nil
}

func planZipReplacements(
	ctx context.Context,
	server resourceapi.Server,
	password []byte,
	matched []matchedZipInput,
) (map[string]zipEntryReplacement, error) {
	replacements := make(map[string]zipEntryReplacement)

	for _, item := range matched {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("pack canceled: %w", ctxErr)
		}
		rep, modified, err := inspectZipEntryChange(ctx, server, password, item)
		if err != nil {
			return nil, err
		}
		if modified {
			replacements[rep.name] = rep
		}
	}
	return replacements, nil
}

func inspectZipEntryChange(
	ctx context.Context,
	server resourceapi.Server,
	password []byte,
	item matchedZipInput,
) (zipEntryReplacement, bool, error) {
	inputBytes, err := os.ReadFile(item.filePath)
	if err != nil {
		return zipEntryReplacement{}, false, fmt.Errorf("read input %q: %w", item.filePath, err)
	}

	origPlain, err := readVerifiedZipEntry(item.baseFile, password)
	if err != nil {
		return zipEntryReplacement{}, false, err
	}

	f := item.baseFile
	hasSchema := false
	if path.Ext(f.Name) == ".bytes" {
		_, lookupErr := table.LookupFlatData(server, f.Name)
		if lookupErr == nil {
			hasSchema = true
		} else if !errors.Is(lookupErr, table.ErrSchemaNotFound) {
			return zipEntryReplacement{}, false, fmt.Errorf("lookup schema for %q: %w", f.Name, lookupErr)
		}
	}

	if !hasSchema {
		if bytes.Equal(origPlain, inputBytes) {
			return zipEntryReplacement{}, false, nil
		}
		return zipEntryReplacement{}, false, fmt.Errorf(
			"cannot modify entry %q without a FlatData schema: %w",
			f.Name, ErrSchemaNotFound,
		)
	}

	origJSON, err := table.DecodeFlatDataToJSON(ctx, server, f.Name, origPlain)
	if err != nil {
		return zipEntryReplacement{}, false, fmt.Errorf("decode base entry %q: %w", f.Name, err)
	}

	equal, eqErr := exceldb.JSONSemanticallyEqual(origJSON, inputBytes)
	if eqErr != nil {
		return zipEntryReplacement{}, false, fmt.Errorf("invalid JSON in %q: %w", f.Name, eqErr)
	}
	if equal {
		return zipEntryReplacement{}, false, nil
	}

	if rtErr := table.VerifyFlatDataRoundTrip(server, f.Name, origPlain); rtErr != nil {
		return zipEntryReplacement{}, false, translateRoundTripError(rtErr)
	}

	newPlain, encErr := table.EncodeFlatDataFromJSON(server, f.Name, inputBytes)
	if encErr != nil {
		return zipEntryReplacement{}, false, fmt.Errorf("encode %q: %w", f.Name, encErr)
	}
	if rtErr := table.VerifyFlatDataRoundTrip(server, f.Name, newPlain); rtErr != nil {
		return zipEntryReplacement{}, false, translateRoundTripError(rtErr)
	}
	return zipEntryReplacement{
		name:     f.Name,
		newPlain: newPlain,
	}, true, nil
}

func readVerifiedZipEntry(f *zip.File, password []byte) ([]byte, error) {
	vr, err := archive.OpenVerifiedEntry(f, password, true)
	if err != nil {
		return nil, fmt.Errorf("open base entry %q: %w", f.Name, err)
	}
	data, readErr := io.ReadAll(vr)
	closeErr := vr.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read base entry %q: %w", f.Name, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close base entry %q: %w", f.Name, closeErr)
	}
	return data, nil
}

func writeAndVerifyStagedZip(ctx context.Context, packCtx zipPackContext) (fileDigest, error) {
	outDir := filepath.Dir(packCtx.outputPath)
	outBase := filepath.Base(packCtx.outputPath)

	outRoot, err := atomicfile.OpenRoot(outDir)
	if err != nil {
		return fileDigest{}, fmt.Errorf("open output root: %w", err)
	}
	defer outRoot.Close()

	pending, err := atomicfile.Create(outRoot, outBase)
	if err != nil {
		return fileDigest{}, fmt.Errorf("stage output zip: %w", err)
	}
	defer func() {
		_ = pending.Abort()
	}()

	if len(packCtx.replacements) == 0 {
		if copyErr := copyFile(packCtx.basePath, pending.File()); copyErr != nil {
			return fileDigest{}, copyErr
		}
	} else {
		if writeErr := writeRepackedZip(packCtx, pending.File()); writeErr != nil {
			return fileDigest{}, writeErr
		}
	}
	if closeErr := pending.Close(); closeErr != nil {
		return fileDigest{}, fmt.Errorf("close staged zip: %w", closeErr)
	}

	stagedPath := filepath.Join(outDir, pending.TempRelPath())
	if verifyErr := verifyStagedZip(ctx, packCtx, stagedPath); verifyErr != nil {
		return fileDigest{}, verifyErr
	}

	if closeErr := packCtx.baseCloser.Close(); closeErr != nil {
		return fileDigest{}, closeErr
	}

	digest, err := hashFile(stagedPath)
	if err != nil {
		return fileDigest{}, err
	}
	if commitErr := pending.Commit(); commitErr != nil {
		return fileDigest{}, fmt.Errorf("commit packed zip: %w", commitErr)
	}
	return digest, nil
}

func writeRepackedZip(packCtx zipPackContext, dst io.Writer) error {
	zw := zip.NewWriter(dst)
	for _, f := range packCtx.baseReader.File {
		if rep, ok := packCtx.replacements[f.Name]; ok {
			if err := archive.WriteEncryptedEntry(zw, f.FileHeader, rep.newPlain, packCtx.password); err != nil {
				_ = zw.Close()
				return fmt.Errorf("write encrypted entry %q: %w", f.Name, err)
			}
			continue
		}
		if err := zw.Copy(f); err != nil {
			_ = zw.Close()
			return fmt.Errorf("copy unmodified entry %q: %w", f.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("finalize packed zip: %w", err)
	}
	return nil
}

func verifyStagedZip(ctx context.Context, packCtx zipPackContext, stagedPath string) error {
	stagedZR, err := zip.OpenReader(stagedPath)
	if err != nil {
		return fmt.Errorf("reopen staged zip: %w: %w", ErrZipIntegrity, err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = stagedZR.Close()
		}
	}()

	if len(stagedZR.File) != len(packCtx.baseReader.File) {
		return fmt.Errorf(
			"staged zip entry count %d != base %d: %w",
			len(stagedZR.File), len(packCtx.baseReader.File), ErrZipIntegrity,
		)
	}

	for i, origFile := range packCtx.baseReader.File {
		gotFile := stagedZR.File[i]
		if gotFile.Name != origFile.Name {
			return fmt.Errorf("staged zip entry %d name %q != %q: %w", i, gotFile.Name, origFile.Name, ErrZipIntegrity)
		}
		if origFile.FileInfo().IsDir() {
			continue
		}
		if rep, ok := packCtx.replacements[origFile.Name]; ok {
			if vErr := verifyModifiedZipEntry(ctx, packCtx, gotFile, rep); vErr != nil {
				return vErr
			}
			continue
		}
		if vErr := verifyUnmodifiedRawBytes(origFile, gotFile); vErr != nil {
			return vErr
		}
		if _, vErr := readVerifiedZipEntry(gotFile, packCtx.password); vErr != nil {
			return fmt.Errorf("verify unmodified entry %q: %w", gotFile.Name, vErr)
		}
	}
	closed = true
	if closeErr := stagedZR.Close(); closeErr != nil {
		return fmt.Errorf("close staged zip: %w", closeErr)
	}
	return nil
}

func verifyModifiedZipEntry(
	ctx context.Context,
	packCtx zipPackContext,
	gotFile *zip.File,
	rep zipEntryReplacement,
) error {
	gotPlain, err := readVerifiedZipEntry(gotFile, packCtx.password)
	if err != nil {
		return fmt.Errorf("verify modified entry %q: %w", gotFile.Name, err)
	}
	if !bytes.Equal(gotPlain, rep.newPlain) {
		return fmt.Errorf("modified entry %q bytes differ after reopen: %w", gotFile.Name, ErrZipIntegrity)
	}
	if _, err = table.DecodeFlatDataToJSON(ctx, packCtx.server, gotFile.Name, gotPlain); err != nil {
		return fmt.Errorf("re-decode modified entry %q: %w", gotFile.Name, err)
	}
	return nil
}

func verifyUnmodifiedRawBytes(origFile, gotFile *zip.File) error {
	origRaw, err := readRawEntry(origFile)
	if err != nil {
		return err
	}
	gotRaw, err := readRawEntry(gotFile)
	if err != nil {
		return err
	}
	if !bytes.Equal(origRaw, gotRaw) {
		return fmt.Errorf("unmodified entry %q raw bytes changed: %w", origFile.Name, ErrZipIntegrity)
	}
	return nil
}

func readRawEntry(f *zip.File) ([]byte, error) {
	r, err := f.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("open raw entry %q: %w: %w", f.Name, ErrZipIntegrity, err)
	}
	data, readErr := io.ReadAll(r)
	if readErr != nil {
		return nil, fmt.Errorf("read raw entry %q: %w: %w", f.Name, ErrZipIntegrity, readErr)
	}
	return data, nil
}
