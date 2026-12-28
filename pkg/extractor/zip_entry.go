package extractor

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/arisu-archive/assets-dumper/pkg/zipcrypto"
)

const (
	atomicTempRandomBytes = 8
	atomicTempMaxAttempts = 16
	dirPerm               = 0o755
	filePerm              = 0o644
	zipCryptoHeaderSize   = 12
)

var (
	// ErrZipIntegrity indicates a ZIP entry failed decryption, decompression, size, or CRC32 verification.
	ErrZipIntegrity = errors.New("zip entry integrity check failed")
	// ErrUnsafePath indicates an archive or catalog entry contains an unsafe relative path.
	ErrUnsafePath = errors.New("unsafe archive entry path")
	// ErrNestedPatchPack indicates a nested TablePatchPack archive was passed without a TableCatalog.
	ErrNestedPatchPack = errors.New("nested TablePatchPack requires --catalog")
	// ErrConflictingCatalogAndKey indicates catalog-driven raw extraction was combined with a database key.
	ErrConflictingCatalogAndKey = errors.New("cannot use catalog raw extraction with database key")
	// ErrCatalogMismatch indicates an archive or its contents disagree with the supplied TableCatalog.
	ErrCatalogMismatch = errors.New("archive does not match table catalog")
	// ErrDestinationCollision indicates two outputs collide case-insensitively on the same destination path.
	ErrDestinationCollision = errors.New("case-insensitive destination path collision")
)

type verifiedZipReader struct {
	name           string
	r              io.Reader
	closer         io.Closer
	compressedTail *bufio.Reader
	hash           hash.Hash32
	expectedSize   uint64
	expectedCRC    uint32
	nread          uint64
	verified       bool
	closed         bool
	err            error
}

type multiCloser struct {
	closers []io.Closer
}

func (m *multiCloser) Close() error {
	var errs []error
	for i := len(m.closers) - 1; i >= 0; i-- {
		if m.closers[i] == nil {
			continue
		}
		if err := m.closers[i].Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func newVerifiedZipReader(
	file *zip.File,
	r io.Reader,
	closer io.Closer,
	compressedTail *bufio.Reader,
) *verifiedZipReader {
	return &verifiedZipReader{
		name:           file.Name,
		r:              r,
		closer:         closer,
		compressedTail: compressedTail,
		hash:           crc32.NewIEEE(),
		expectedSize:   file.UncompressedSize64,
		expectedCRC:    file.CRC32,
	}
}

func openVerifiedZipEntry(file *zip.File, password []byte, requireEncrypted bool) (io.ReadCloser, error) {
	encrypted := zipcrypto.IsEncrypted(file.Flags)
	if requireEncrypted && !encrypted {
		return nil, fmt.Errorf("zip entry %q is not encrypted: %w", file.Name, zipcrypto.ErrNotEncrypted)
	}
	if encrypted {
		return openEncryptedZipEntry(file, password)
	}
	return openPlainZipEntry(file)
}

func openEncryptedZipEntry(file *zip.File, password []byte) (io.ReadCloser, error) {
	if len(password) == 0 {
		return nil, fmt.Errorf("zip entry %q is encrypted without a password: %w", file.Name, ErrZipIntegrity)
	}
	raw, err := file.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("failed to open raw zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
	}
	zr, err := zipcrypto.NewReader(file.FileHeader, raw, password)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
	}

	switch file.Method {
	case zip.Store:
		if file.CompressedSize64 < zipCryptoHeaderSize ||
			file.CompressedSize64-zipCryptoHeaderSize != file.UncompressedSize64 {
			return nil, fmt.Errorf(
				"zip entry %q encrypted store compressed size %d != %d + uncompressed size %d: %w",
				file.Name, file.CompressedSize64, zipCryptoHeaderSize, file.UncompressedSize64, ErrZipIntegrity,
			)
		}
		return newVerifiedZipReader(file, zr, nil, nil), nil
	case zip.Deflate:
		br := bufio.NewReader(zr)
		fr := flate.NewReader(br)
		return newVerifiedZipReader(file, fr, fr, br), nil
	default:
		return nil, fmt.Errorf(
			"zip entry %q uses unsupported compression method %d: %w",
			file.Name, file.Method, ErrZipIntegrity,
		)
	}
}

func openPlainZipEntry(file *zip.File) (io.ReadCloser, error) {
	if file.Method != zip.Store && file.Method != zip.Deflate {
		return nil, fmt.Errorf(
			"zip entry %q uses unsupported compression method %d: %w",
			file.Name, file.Method, ErrZipIntegrity,
		)
	}
	if file.Method == zip.Store && file.CompressedSize64 != file.UncompressedSize64 {
		return nil, fmt.Errorf(
			"zip entry %q store compressed size %d != uncompressed size %d: %w",
			file.Name, file.CompressedSize64, file.UncompressedSize64, ErrZipIntegrity,
		)
	}
	if zipcrypto.HasDataDescriptor(file.Flags) {
		rc, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("failed to open zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
		}
		return newVerifiedZipReader(file, rc, rc, nil), nil
	}

	raw, err := file.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("failed to open raw zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
	}
	if file.Method == zip.Store {
		return newVerifiedZipReader(file, raw, nil, nil), nil
	}
	br := bufio.NewReader(raw)
	fr := flate.NewReader(br)
	return newVerifiedZipReader(file, fr, fr, br), nil
}

func (r *verifiedZipReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}

	n, readErr := r.r.Read(p)
	if n > 0 {
		un := uint64(n)
		if un > r.expectedSize || r.nread > r.expectedSize-un {
			r.err = fmt.Errorf(
				"zip entry %q uncompressed size exceeds declared %d bytes: %w",
				r.name, r.expectedSize, ErrZipIntegrity,
			)
			return 0, r.err
		}
		r.nread += un
		_, _ = r.hash.Write(p[:n])
	}

	if readErr == nil {
		return n, nil
	}
	if readErr != io.EOF {
		r.err = fmt.Errorf("zip entry %q read failed: %w: %w", r.name, ErrZipIntegrity, readErr)
		return 0, r.err
	}

	if err := r.verifyOnEOF(); err != nil {
		r.err = err
		return 0, r.err
	}

	r.verified = true
	r.err = io.EOF
	return n, io.EOF
}

func (r *verifiedZipReader) verifyOnEOF() error {
	if r.nread != r.expectedSize {
		return fmt.Errorf(
			"zip entry %q uncompressed size mismatch: got %d, want %d: %w",
			r.name, r.nread, r.expectedSize, ErrZipIntegrity,
		)
	}
	if actualCRC := r.hash.Sum32(); actualCRC != r.expectedCRC {
		return fmt.Errorf(
			"zip entry %q CRC32 mismatch: got %08x, want %08x: %w",
			r.name, actualCRC, r.expectedCRC, ErrZipIntegrity,
		)
	}
	if r.compressedTail == nil {
		return nil
	}
	if rem := r.compressedTail.Buffered(); rem > 0 {
		return fmt.Errorf(
			"zip entry %q has %d trailing compressed bytes after deflate stream: %w",
			r.name, rem, ErrZipIntegrity,
		)
	}
	var extra [1]byte
	nExtra, tailErr := r.compressedTail.Read(extra[:])
	if nExtra > 0 {
		return fmt.Errorf(
			"zip entry %q has trailing unread compressed data after deflate stream: %w",
			r.name, ErrZipIntegrity,
		)
	}
	if tailErr != io.EOF {
		return fmt.Errorf(
			"zip entry %q failed checking compressed stream EOF: %w: %w",
			r.name, ErrZipIntegrity, tailErr,
		)
	}
	return nil
}

func (r *verifiedZipReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.closer == nil {
		return nil
	}
	if err := r.closer.Close(); err != nil {
		return fmt.Errorf("failed to close zip entry %q: %w", r.name, err)
	}
	return nil
}

func isNestedPatchPackZip(inputPath string, zr *zip.Reader) bool {
	if strings.HasPrefix(strings.ToLower(filepath.Base(inputPath)), "tablepatchpack_") {
		return true
	}
	hasInnerZip := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if zipcrypto.IsEncrypted(f.Flags) || !strings.EqualFold(path.Ext(f.Name), ".zip") {
			return false
		}
		hasInnerZip = true
	}
	return hasInnerZip
}

func validateSafeRelativePath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
		}
	}
	return raw, nil
}

func writeAtomicallyInRoot(root *os.Root, relPath string, r io.Reader) error {
	dir := path.Dir(relPath)
	if dir != "." {
		if err := root.MkdirAll(dir, dirPerm); err != nil {
			return fmt.Errorf("failed to create directory %q: %w", dir, err)
		}
	}

	tmpRel, tmpFile, err := createTempInRoot(root, dir)
	if err != nil {
		return err
	}

	closed := false
	committed := false
	defer func() {
		if !closed {
			_ = tmpFile.Close()
		}
		if !committed {
			_ = root.Remove(tmpRel)
		}
	}()

	if _, copyErr := io.Copy(tmpFile, r); copyErr != nil {
		return fmt.Errorf("failed to write %q: %w", relPath, copyErr)
	}

	closed = true
	if closeErr := tmpFile.Close(); closeErr != nil {
		return fmt.Errorf("failed to close temporary file for %q: %w", relPath, closeErr)
	}

	if renameErr := root.Rename(tmpRel, relPath); renameErr != nil {
		return fmt.Errorf("failed to commit %q: %w", relPath, renameErr)
	}
	committed = true
	return nil
}

func createTempInRoot(root *os.Root, dir string) (string, *os.File, error) {
	var randBuf [atomicTempRandomBytes]byte
	for range atomicTempMaxAttempts {
		if _, err := rand.Read(randBuf[:]); err != nil {
			return "", nil, fmt.Errorf("failed to generate temporary file name: %w", err)
		}
		name := ".extract-" + hex.EncodeToString(randBuf[:]) + ".tmp"
		rel := name
		if dir != "." {
			rel = path.Join(dir, name)
		}
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
		if err == nil {
			return rel, f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("failed to create temporary file in %q: %w", dir, err)
		}
	}
	return "", nil, fmt.Errorf("failed to allocate unique temporary file in %q", dir)
}
