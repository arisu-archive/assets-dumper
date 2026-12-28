package extractor

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

func zipExtractor(ctx context.Context, inputPath string) (*Result, error) {
	zipReader, zipReaderErr := zip.OpenReader(inputPath)
	if zipReaderErr != nil {
		return nil, fmt.Errorf("failed to open zip file: %w", zipReaderErr)
	}

	if isNestedPatchPackZip(inputPath, &zipReader.Reader) {
		_ = zipReader.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(inputPath), ErrNestedPatchPack)
	}

	slog.DebugContext(ctx, "Deriving key from zip filename", "file", filepath.Base(inputPath))
	fileName := filepath.Base(inputPath)
	key := fbsutils.CreateZipPassword(fileName)

	closers := &multiCloser{
		closers: make([]io.Closer, 0, len(zipReader.File)+1),
	}
	closers.closers = append(closers.closers, zipReader)

	files := make([]ExtractedFile, 0, len(zipReader.File))
	for _, file := range zipReader.File {
		if file.FileInfo().IsDir() {
			continue
		}
		if _, pathErr := validateSafeRelativePath(file.Name); pathErr != nil {
			_ = closers.Close()
			return nil, fmt.Errorf("invalid zip entry path in %s: %w", fileName, pathErr)
		}

		vr, openErr := openVerifiedZipEntry(file, key, true)
		if openErr != nil {
			_ = closers.Close()
			return nil, fmt.Errorf("failed to open zip entry in %s: %w", fileName, openErr)
		}
		closers.closers = append(closers.closers, vr)

		// All flatdata is encrypted.
		files = append(files, ExtractedFile{
			Name:        file.Name,
			Size:        file.UncompressedSize64,
			Reader:      vr,
			IsEncrypted: true,
		})
	}

	// Folder should be the name of the zip file without the extension.
	folder := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	return &Result{
		rc:     closers,
		Folder: folder,
		Files:  files,
	}, nil
}
