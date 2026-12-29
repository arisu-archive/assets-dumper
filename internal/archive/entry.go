package archive

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

var (
	// ErrZipIntegrity indicates a ZIP entry failed decryption, decompression, size, or CRC32 verification.
	ErrZipIntegrity = errors.New("zip entry integrity check failed")
	// ErrNestedPatchPack indicates a nested TablePatchPack archive was passed without a TableCatalog.
	ErrNestedPatchPack = errors.New("nested TablePatchPack requires --catalog")
)

// MultiCloser closes registered io.Closers in reverse (LIFO) order and joins errors.
type MultiCloser struct {
	closers []io.Closer
}

// NewMultiCloser creates a MultiCloser pre-sized for capacity closers.
func NewMultiCloser(capacity int) *MultiCloser {
	return &MultiCloser{
		closers: make([]io.Closer, 0, max(capacity, 0)),
	}
}

// Add registers c to be closed when Close is called.
func (m *MultiCloser) Add(c io.Closer) {
	if c != nil {
		m.closers = append(m.closers, c)
	}
}

// Close closes all registered closers in LIFO order.
func (m *MultiCloser) Close() error {
	var errs []error
	for _, c := range slices.Backward(m.closers) {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type verifiedZipReader struct {
	name           string
	r              io.Reader
	closer         io.Closer
	compressedTail *bufio.Reader
	tailCheck      func() error
	hash           hash.Hash32
	expectedSize   uint64
	expectedCRC    uint32
	nread          uint64
	verified       bool
	closed         bool
	err            error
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

// OpenVerifiedEntry opens a ZIP entry (plain or ZipCrypto-encrypted) and enforces
// declared uncompressed size, IEEE CRC32, and absence of trailing deflate bytes.
func OpenVerifiedEntry(file *zip.File, password []byte, requireEncrypted bool) (io.ReadCloser, error) {
	encrypted := IsEncrypted(file.Flags)
	if requireEncrypted && !encrypted {
		return nil, fmt.Errorf("zip entry %q is not encrypted: %w", file.Name, ErrNotEncrypted)
	}
	if encrypted {
		return openEncryptedEntry(file, password)
	}
	return openPlainEntry(file)
}

func openEncryptedEntry(file *zip.File, password []byte) (io.ReadCloser, error) {
	if len(password) == 0 {
		return nil, fmt.Errorf("zip entry %q is encrypted without a password: %w", file.Name, ErrZipIntegrity)
	}
	raw, err := file.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("open raw zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
	}
	zr, err := NewZipCryptoReader(file.FileHeader, raw, password)
	if err != nil {
		return nil, fmt.Errorf("decrypt zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
	}

	switch file.Method {
	case zip.Store:
		if file.CompressedSize64 < ZipCryptoHeaderSize ||
			file.CompressedSize64-ZipCryptoHeaderSize != file.UncompressedSize64 {
			return nil, fmt.Errorf(
				"zip entry %q encrypted store compressed size %d != %d + uncompressed size %d: %w",
				file.Name, file.CompressedSize64, ZipCryptoHeaderSize, file.UncompressedSize64, ErrZipIntegrity,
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

func openPlainEntry(file *zip.File) (io.ReadCloser, error) {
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
	if HasDataDescriptor(file.Flags) {
		rc, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
		}
		vr := newVerifiedZipReader(file, rc, rc, nil)
		if file.Method == zip.Deflate {
			vr.tailCheck = func() error {
				return verifyDeflateStreamExhausted(file)
			}
		}
		return vr, nil
	}

	raw, err := file.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("open raw zip entry %q: %w: %w", file.Name, ErrZipIntegrity, err)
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
	if r.compressedTail != nil {
		if err := checkNoTrailingCompressedBytes(r.name, r.compressedTail); err != nil {
			return err
		}
	}
	if r.tailCheck != nil {
		return r.tailCheck()
	}
	return nil
}

func checkNoTrailingCompressedBytes(name string, compressedTail *bufio.Reader) error {
	if rem := compressedTail.Buffered(); rem > 0 {
		return fmt.Errorf(
			"zip entry %q has %d trailing compressed bytes after deflate stream: %w",
			name, rem, ErrZipIntegrity,
		)
	}
	var extra [1]byte
	nExtra, tailErr := compressedTail.Read(extra[:])
	if nExtra > 0 {
		return fmt.Errorf(
			"zip entry %q has trailing unread compressed data after deflate stream: %w",
			name, ErrZipIntegrity,
		)
	}
	if tailErr != io.EOF {
		return fmt.Errorf(
			"zip entry %q failed checking compressed stream EOF: %w: %w",
			name, ErrZipIntegrity, tailErr,
		)
	}
	return nil
}

func verifyDeflateStreamExhausted(file *zip.File) error {
	if file.UncompressedSize64 >= math.MaxInt64 {
		return fmt.Errorf(
			"zip entry %q uncompressed size %d overflows int64: %w",
			file.Name, file.UncompressedSize64, ErrZipIntegrity,
		)
	}
	raw, err := file.OpenRaw()
	if err != nil {
		return fmt.Errorf("open raw zip entry %q for tail check: %w: %w", file.Name, ErrZipIntegrity, err)
	}
	br := bufio.NewReader(raw)
	fr := flate.NewReader(br)
	_, copyErr := io.Copy(io.Discard, io.LimitReader(fr, int64(file.UncompressedSize64)+1))
	closeErr := fr.Close()
	if copyErr != nil {
		return fmt.Errorf("verify deflate stream %q: %w: %w", file.Name, ErrZipIntegrity, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close deflate verifier %q: %w: %w", file.Name, ErrZipIntegrity, closeErr)
	}
	return checkNoTrailingCompressedBytes(file.Name, br)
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
		return fmt.Errorf("close zip entry %q: %w", r.name, err)
	}
	return nil
}

// WriteEncryptedEntry compresses (when header.Method == zip.Deflate), encrypts
// with PKWARE ZipCrypto using password, and writes plain into zw via CreateRaw.
func WriteEncryptedEntry(zw *zip.Writer, header zip.FileHeader, plain, password []byte) error {
	if len(password) == 0 {
		return ErrEmptyPassword
	}

	payload, err := preparePayload(header.Method, plain)
	if err != nil {
		return fmt.Errorf("prepare payload for %q: %w", header.Name, err)
	}

	crc := crc32.ChecksumIEEE(plain)
	uncompressedSize := uint64(len(plain))
	compressedSize := uint64(ZipCryptoHeaderSize) + uint64(len(payload))

	fh := header
	fh.Flags = (fh.Flags | FlagIsEncrypted) &^ FlagHasDataDescriptor
	fh.Extra = nil
	fh.CRC32 = crc
	fh.UncompressedSize64 = uncompressedSize
	fh.CompressedSize64 = compressedSize
	if uncompressedSize <= math.MaxUint32 {
		//nolint:staticcheck // Populating legacy 32-bit size fields for CreateRaw compatibility.
		fh.UncompressedSize = uint32(uncompressedSize)
	} else {
		//nolint:staticcheck // Signal ZIP64 in legacy field when exceeding 32-bit max.
		fh.UncompressedSize = math.MaxUint32
	}
	if compressedSize <= math.MaxUint32 {
		//nolint:staticcheck // Populating legacy 32-bit size fields for CreateRaw compatibility.
		fh.CompressedSize = uint32(compressedSize)
	} else {
		//nolint:staticcheck // Signal ZIP64 in legacy field when exceeding 32-bit max.
		fh.CompressedSize = math.MaxUint32
	}

	rawW, err := zw.CreateRaw(&fh)
	if err != nil {
		return fmt.Errorf("create raw zip entry %q: %w", fh.Name, err)
	}

	encW, err := NewZipCryptoWriter(rawW, password, byte(crc>>24))
	if err != nil {
		return fmt.Errorf("init zipcrypto writer for %q: %w", fh.Name, err)
	}
	if _, writeErr := encW.Write(payload); writeErr != nil {
		return fmt.Errorf("write encrypted entry %q: %w", fh.Name, writeErr)
	}
	return nil
}

func preparePayload(method uint16, plain []byte) ([]byte, error) {
	switch method {
	case zip.Store:
		return plain, nil
	case zip.Deflate:
		var buf bytes.Buffer
		fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			return nil, fmt.Errorf("create deflate writer: %w", err)
		}
		if _, writeErr := fw.Write(plain); writeErr != nil {
			_ = fw.Close()
			return nil, fmt.Errorf("deflate payload: %w", writeErr)
		}
		if closeErr := fw.Close(); closeErr != nil {
			return nil, fmt.Errorf("close deflate writer: %w", closeErr)
		}
		return buf.Bytes(), nil
	default:
		return nil, fmt.Errorf("unsupported compression method %d: %w", method, ErrZipIntegrity)
	}
}

// IsNestedPatchPack reports whether inputPath/zr represents a Japan-style
// outer TablePatchPack archive containing unencrypted inner .zip bundles.
func IsNestedPatchPack(inputPath string, zr *zip.Reader) bool {
	if strings.HasPrefix(strings.ToLower(filepath.Base(inputPath)), "tablepatchpack_") {
		return true
	}
	hasInnerZip := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if IsEncrypted(f.Flags) || !strings.EqualFold(path.Ext(f.Name), ".zip") {
			return false
		}
		hasInnerZip = true
	}
	return hasInnerZip
}
