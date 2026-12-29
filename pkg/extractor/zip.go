package extractor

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
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

type plannedZipEntry struct {
	file    *zip.File
	destRel string
}

type openedZipEntry struct {
	plannedZipEntry
	reader io.Reader
}

func extractZip(ctx context.Context, server resourceapi.Server, inputPath, outputDir string) error {
	zr, err := zip.OpenReader(inputPath)
	if err != nil {
		return fmt.Errorf("open zip file: %w", err)
	}

	req := zipExtractRequest{
		server:    server,
		inputPath: inputPath,
		outputDir: outputDir,
		reader:    &zr.Reader,
	}
	extractErr := extractOpenZip(ctx, req)
	closeErr := zr.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("close zip file: %w", closeErr)
	}
	return nil
}

type zipExtractRequest struct {
	server    resourceapi.Server
	inputPath string
	outputDir string
	reader    *zip.Reader
}

type zipExtractSession struct {
	server  resourceapi.Server
	subRoot *os.Root
	staged  []*atomicfile.Pending
}

func extractOpenZip(ctx context.Context, req zipExtractRequest) error {
	fileName := filepath.Base(req.inputPath)
	if archive.IsNestedPatchPack(req.inputPath, req.reader) {
		return fmt.Errorf("%s: %w", fileName, ErrNestedPatchPack)
	}

	planned, err := planZipEntries(fileName, req.reader.File)
	if err != nil {
		return err
	}

	folder := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	if _, pathErr := atomicfile.ValidateRelativePath(folder); pathErr != nil {
		return fmt.Errorf("invalid output folder %q: %w", folder, pathErr)
	}

	logging.FromContext(ctx).DebugContext(ctx, "Deriving key from zip filename", "file", fileName)
	password := fbsutils.CreateZipPassword(fileName)

	opened, closers, err := preflightOpenZipEntries(fileName, password, planned)
	if err != nil {
		return err
	}

	extractErr := writeOpenedZipEntries(ctx, req, folder, opened)
	closeErr := closers.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("close zip entries in %s: %w", fileName, closeErr)
	}
	return nil
}

func preflightOpenZipEntries(
	fileName string,
	password []byte,
	planned []plannedZipEntry,
) ([]openedZipEntry, *archive.MultiCloser, error) {
	closers := archive.NewMultiCloser(len(planned))
	opened := make([]openedZipEntry, 0, len(planned))

	for _, item := range planned {
		vr, openErr := archive.OpenVerifiedEntry(item.file, password, true)
		if openErr != nil {
			_ = closers.Close()
			return nil, nil, fmt.Errorf("open zip entry in %s: %w", fileName, openErr)
		}
		closers.Add(vr)
		opened = append(opened, openedZipEntry{
			plannedZipEntry: item,
			reader:          vr,
		})
	}
	return opened, closers, nil
}

func writeOpenedZipEntries(
	ctx context.Context,
	req zipExtractRequest,
	folder string,
	opened []openedZipEntry,
) error {
	outRoot, err := atomicfile.OpenRoot(req.outputDir)
	if err != nil {
		return fmt.Errorf("open output root: %w", err)
	}
	defer outRoot.Close()

	subRoot, err := atomicfile.OpenSubRoot(outRoot, folder)
	if err != nil {
		return fmt.Errorf("open folder root %q: %w", folder, err)
	}
	defer subRoot.Close()

	session := &zipExtractSession{
		server:  req.server,
		subRoot: subRoot,
	}
	return session.extractEntries(ctx, opened)
}

func planZipEntries(fileName string, files []*zip.File) ([]plannedZipEntry, error) {
	planned := make([]plannedZipEntry, 0, len(files))
	tracker := atomicfile.NewCollisionTracker(len(files))

	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanRel, pathErr := atomicfile.ValidateRelativePath(f.Name)
		if pathErr != nil {
			return nil, fmt.Errorf("invalid zip entry path in %s: %w", fileName, pathErr)
		}
		destRel := strings.TrimSuffix(cleanRel, path.Ext(cleanRel)) + ".json"
		if colErr := tracker.Add(destRel, f.Name); colErr != nil {
			return nil, fmt.Errorf("plan zip outputs in %s: %w", fileName, colErr)
		}
		planned = append(planned, plannedZipEntry{
			file:    f,
			destRel: destRel,
		})
	}
	return planned, nil
}

func (s *zipExtractSession) extractEntries(ctx context.Context, opened []openedZipEntry) error {
	s.staged = make([]*atomicfile.Pending, 0, len(opened))
	defer func() {
		for _, p := range s.staged {
			_ = p.Abort()
		}
	}()

	for _, item := range opened {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("zip extraction canceled: %w", ctxErr)
		}
		if err := s.stageSingleEntry(ctx, item); err != nil {
			return err
		}
	}

	for _, p := range s.staged {
		if commitErr := p.Commit(); commitErr != nil {
			return fmt.Errorf("commit zip output %q: %w", p.TargetRelPath(), commitErr)
		}
	}
	return nil
}

func (s *zipExtractSession) stageSingleEntry(ctx context.Context, item openedZipEntry) error {
	if item.file.UncompressedSize64 == 0 {
		return s.stageZeroSizeEntry(item)
	}

	reader, skip, err := s.prepareEntryReader(ctx, item.file.Name, item.reader)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	return s.stageReader(item.destRel, reader)
}

func (s *zipExtractSession) stageZeroSizeEntry(item openedZipEntry) error {
	n, err := io.Copy(io.Discard, item.reader)
	if err != nil {
		return fmt.Errorf("integrity failure reading zero-size entry %q: %w", item.file.Name, err)
	}
	if n > 0 {
		return fmt.Errorf(
			"entry %q declared size 0 but produced %d bytes: %w",
			item.file.Name, n, ErrZipIntegrity,
		)
	}
	if strings.EqualFold(path.Ext(item.file.Name), ".bytes") {
		return fmt.Errorf("encrypted flatdata entry %q is empty (size 0): %w", item.file.Name, ErrZipIntegrity)
	}
	return s.stageReader(item.destRel, bytes.NewReader(nil))
}

func (s *zipExtractSession) stageReader(destRel string, r io.Reader) error {
	pending, err := atomicfile.Create(s.subRoot, destRel)
	if err != nil {
		return fmt.Errorf("stage %q: %w", destRel, err)
	}
	s.staged = append(s.staged, pending)
	if _, copyErr := io.Copy(pending.File(), r); copyErr != nil {
		return fmt.Errorf("write %q: %w", destRel, copyErr)
	}
	if closeErr := pending.Close(); closeErr != nil {
		return fmt.Errorf("close staged %q: %w", destRel, closeErr)
	}
	return nil
}

func (s *zipExtractSession) prepareEntryReader(
	ctx context.Context,
	name string,
	vr io.Reader,
) (io.Reader, bool, error) {
	if path.Ext(name) != ".bytes" {
		return vr, false, nil
	}

	jsonData, err := table.DecodeFlatDataStream(ctx, s.server, name, vr)
	if err == nil {
		return bytes.NewReader(jsonData), false, nil
	}
	if errors.Is(err, ErrZipIntegrity) {
		return nil, false, fmt.Errorf("integrity failure reading %q: %w", name, err)
	}
	if errors.Is(err, table.ErrSchemaNotFound) {
		logging.FromContext(ctx).WarnContext(ctx, "flatdata schema not found, writing raw entry", "name", name)
		return vr, false, nil
	}
	if errors.Is(err, table.ErrFlatbufferUnmarshal) {
		logging.FromContext(ctx).WarnContext(
			ctx,
			"failed to unmarshal flatbuffer, skipping this file",
			"file", name,
			"error", err,
		)
		return nil, true, nil
	}
	return nil, false, fmt.Errorf("decrypt %q: %w", name, err)
}
