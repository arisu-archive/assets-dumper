package extractor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/arisu-archive/assets-dumper/pkg/decryption"
)

const decryptorNotFoundPrefix = "decryptor not found for file:"

type Result struct {
	rc        io.Closer
	Folder    string
	Files     []ExtractedFile
	decryptor decryption.Client
}

type ExtractedFile struct {
	Name        string
	Size        uint64
	Reader      io.Reader
	IsEncrypted bool
}

type plannedLegacySave struct {
	file     ExtractedFile
	cleanRel string
	destRel  string
}

func (e *Result) Close() error {
	if e.rc == nil {
		return nil
	}
	if err := e.rc.Close(); err != nil {
		return fmt.Errorf("failed to close zip reader: %w", err)
	}

	return nil
}

func (e *Result) WithDecryptor(d decryption.Client) *Result {
	e.decryptor = d
	return e
}

func (e *Result) Save(ctx context.Context, outputDir string) error {
	planned, planErr := e.planLegacySaves()
	if planErr != nil {
		return planErr
	}

	if mkdirErr := os.MkdirAll(outputDir, dirPerm); mkdirErr != nil {
		return fmt.Errorf("failed to create output directory: %w", mkdirErr)
	}

	outRoot, err := os.OpenRoot(outputDir)
	if err != nil {
		return fmt.Errorf("failed to open output root: %w", err)
	}
	defer outRoot.Close()

	targetRoot := outRoot
	if e.Folder != "" {
		folderRel, pathErr := validateSafeRelativePath(e.Folder)
		if pathErr != nil {
			return fmt.Errorf("invalid output folder %q: %w", e.Folder, pathErr)
		}
		if mkdirErr := outRoot.MkdirAll(folderRel, dirPerm); mkdirErr != nil {
			return fmt.Errorf("failed to create folder directory %q: %w", folderRel, mkdirErr)
		}
		subRoot, subErr := outRoot.OpenRoot(folderRel)
		if subErr != nil {
			return fmt.Errorf("failed to open folder root %q: %w", folderRel, subErr)
		}
		defer subRoot.Close()
		targetRoot = subRoot
	}

	for _, item := range planned {
		if saveErr := e.saveFile(ctx, targetRoot, item); saveErr != nil {
			return saveErr
		}
	}
	return nil
}

func (e *Result) planLegacySaves() ([]plannedLegacySave, error) {
	planned := make([]plannedLegacySave, 0, len(e.Files))
	seenDest := make(map[string]string, len(e.Files))

	for _, f := range e.Files {
		cleanRel, pathErr := validateSafeRelativePath(f.Name)
		if pathErr != nil {
			return nil, fmt.Errorf("invalid output file name %q: %w", f.Name, pathErr)
		}
		destRel := strings.TrimSuffix(cleanRel, path.Ext(cleanRel)) + ".json"
		lowerDest := strings.ToLower(destRel)
		if prev, dup := seenDest[lowerDest]; dup {
			return nil, fmt.Errorf(
				"destination collision between %q and %q (%q): %w",
				prev, f.Name, destRel, ErrDestinationCollision,
			)
		}
		seenDest[lowerDest] = f.Name
		planned = append(planned, plannedLegacySave{
			file:     f,
			cleanRel: cleanRel,
			destRel:  destRel,
		})
	}
	return planned, nil
}

func (e *Result) saveFile(ctx context.Context, targetRoot *os.Root, item plannedLegacySave) error {
	slog.DebugContext(
		ctx,
		"Saving file",
		"file", item.cleanRel,
		"folder", e.Folder,
	)

	reader, skip, prepErr := e.prepareReader(ctx, item.file)
	if prepErr != nil {
		return prepErr
	}
	if skip {
		return nil
	}

	return writeAtomicallyInRoot(targetRoot, item.destRel, reader)
}

func (e *Result) prepareReader(ctx context.Context, f ExtractedFile) (io.Reader, bool, error) {
	if e.decryptor == nil || !f.IsEncrypted {
		return f.Reader, false, nil
	}
	if f.Size == 0 {
		return e.prepareZeroSizeReader(f)
	}

	dr, dErr := e.decryptor.DecryptionReader(ctx, f.Name, f.Size, f.Reader)
	if dErr != nil {
		if errors.Is(dErr, ErrZipIntegrity) {
			return nil, false, fmt.Errorf("integrity failure reading %q: %w", f.Name, dErr)
		}
		if errors.Is(dErr, decryption.ErrFlatbufferUnmarshalFailed) {
			slog.WarnContext(
				ctx,
				"failed to unmarshal flatbuffer, skipping this file.",
				"file", f.Name, "error", dErr,
			)
			return nil, true, nil
		}
		if strings.HasPrefix(dErr.Error(), decryptorNotFoundPrefix) {
			return f.Reader, false, nil
		}
		return nil, false, fmt.Errorf("failed to decrypt %q: %w", f.Name, dErr)
	}
	return dr, false, nil
}

func (*Result) prepareZeroSizeReader(f ExtractedFile) (io.Reader, bool, error) {
	n, err := io.Copy(io.Discard, f.Reader)
	if err != nil {
		return nil, false, fmt.Errorf("integrity failure reading zero-size entry %q: %w", f.Name, err)
	}
	if n > 0 {
		return nil, false, fmt.Errorf(
			"entry %q declared size 0 but produced %d bytes: %w",
			f.Name, n, ErrZipIntegrity,
		)
	}
	if strings.EqualFold(path.Ext(f.Name), ".bytes") {
		return nil, false, fmt.Errorf("encrypted flatdata entry %q is empty (size 0): %w", f.Name, ErrZipIntegrity)
	}
	return bytes.NewReader(nil), false, nil
}
