package archive

import (
	"archive/zip"
	"crypto/rand"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

const (
	// FlagIsEncrypted is the ZIP general purpose bit flag indicating encryption.
	FlagIsEncrypted uint16 = 0x0001
	// FlagHasDataDescriptor is the ZIP general purpose bit flag indicating a trailing data descriptor.
	FlagHasDataDescriptor uint16 = 0x0008
	// ZipCryptoHeaderSize is the length in bytes of the PKWARE traditional encryption header.
	ZipCryptoHeaderSize = 12

	// Keys0 is the PKWARE APPNOTE 6.2.0 initial ZipCrypto key[0].
	Keys0 uint32 = 0x12345678
	// Keys1 is the PKWARE APPNOTE 6.2.0 initial ZipCrypto key[1].
	Keys1 uint32 = 0x23456789
	// Keys2 is the PKWARE APPNOTE 6.2.0 initial ZipCrypto key[2].
	Keys2 uint32 = 0x34567890

	encryptChunkSize = 4096
)

var (
	// ErrNotEncrypted indicates a ZIP entry does not have the encryption flag set.
	ErrNotEncrypted = errors.New("zip file is not encrypted")
	// ErrInvalidPassword indicates the ZipCrypto encryption header check byte failed.
	ErrInvalidPassword = errors.New("invalid password")
	// ErrEmptyPassword indicates an empty password was provided for ZipCrypto encryption.
	ErrEmptyPassword = errors.New("empty zip password")
)

// IsEncrypted reports whether flags has the ZIP encryption bit set.
func IsEncrypted(flags uint16) bool {
	return flags&FlagIsEncrypted != 0
}

// HasDataDescriptor reports whether flags has the ZIP data descriptor bit set.
func HasDataDescriptor(flags uint16) bool {
	return flags&FlagHasDataDescriptor != 0
}

type cryptoKeys [3]uint32

func newCryptoKeys(password []byte) cryptoKeys {
	k := cryptoKeys{Keys0, Keys1, Keys2}
	for _, p := range password {
		k.update(p)
	}
	return k
}

func (k *cryptoKeys) update(p byte) {
	k[0] = updateCRC32(k[0], p)
	k[1] += k[0] & 0xff
	k[1] = k[1]*134775813 + 1
	k[2] = updateCRC32(k[2], byte(k[1]>>24))
}

func (k *cryptoKeys) streamByte() byte {
	t := k[2] | 2
	return byte(((t * (t ^ 1)) >> 8) & 0xff)
}

func (k *cryptoKeys) decryptByte(c byte) byte {
	p := c ^ k.streamByte()
	k.update(p)
	return p
}

func (k *cryptoKeys) encryptByte(p byte) byte {
	c := p ^ k.streamByte()
	k.update(p)
	return c
}

func updateCRC32(crc uint32, b byte) uint32 {
	return crc32.IEEETable[(crc^uint32(b))&0xff] ^ (crc >> 8)
}

type zipCryptoReader struct {
	rr   io.Reader
	keys cryptoKeys
}

// NewZipCryptoReader returns a streaming decryptor for a PKWARE ZipCrypto entry.
// It reads and validates the 12-byte encryption header before returning.
func NewZipCryptoReader(fh zip.FileHeader, r io.Reader, password []byte) (io.Reader, error) {
	if !IsEncrypted(fh.Flags) {
		return nil, ErrNotEncrypted
	}

	zr := &zipCryptoReader{
		rr:   r,
		keys: newCryptoKeys(password),
	}
	if err := zr.verifyPassword(fh); err != nil {
		return nil, fmt.Errorf("verify zip password: %w", err)
	}
	return zr, nil
}

func (r *zipCryptoReader) Read(p []byte) (int, error) {
	n, readErr := r.rr.Read(p)
	for i := range n {
		p[i] = r.keys.decryptByte(p[i])
	}
	if readErr != nil {
		if errors.Is(readErr, io.EOF) {
			return n, io.EOF
		}
		return n, fmt.Errorf("read encrypted zip entry: %w", readErr)
	}
	return n, nil
}

func (r *zipCryptoReader) verifyPassword(header zip.FileHeader) error {
	var headerBytes [ZipCryptoHeaderSize]byte
	if _, err := io.ReadFull(r.rr, headerBytes[:]); err != nil {
		return fmt.Errorf("read encryption header: %w", err)
	}
	for i := range headerBytes {
		headerBytes[i] = r.keys.decryptByte(headerBytes[i])
	}

	//nolint:staticcheck // ZipCrypto uses ModifiedTime when FlagHasDataDescriptor is set.
	expectedByte := byte(header.ModifiedTime >> 8)
	if !HasDataDescriptor(header.Flags) {
		expectedByte = byte(header.CRC32 >> 24)
	}
	if headerBytes[ZipCryptoHeaderSize-1] != expectedByte {
		return ErrInvalidPassword
	}
	return nil
}

type zipCryptoWriter struct {
	w    io.Writer
	keys cryptoKeys
	buf  [encryptChunkSize]byte
}

// NewZipCryptoWriter returns a streaming encryptor that writes a 12-byte PKWARE
// ZipCrypto encryption header (11 random bytes followed by checkByte) to w and
// encrypts subsequent writes without mutating caller buffers.
func NewZipCryptoWriter(w io.Writer, password []byte, checkByte byte) (io.Writer, error) {
	if len(password) == 0 {
		return nil, ErrEmptyPassword
	}

	zw := &zipCryptoWriter{
		w:    w,
		keys: newCryptoKeys(password),
	}

	var header [ZipCryptoHeaderSize]byte
	if _, err := rand.Read(header[:ZipCryptoHeaderSize-1]); err != nil {
		return nil, fmt.Errorf("generate zipcrypto header: %w", err)
	}
	header[ZipCryptoHeaderSize-1] = checkByte
	for i := range header {
		header[i] = zw.keys.encryptByte(header[i])
	}
	if _, err := zw.w.Write(header[:]); err != nil {
		return nil, fmt.Errorf("write zipcrypto header: %w", err)
	}
	return zw, nil
}

func (w *zipCryptoWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := min(len(p), len(w.buf))
		for i := range chunk {
			w.buf[i] = w.keys.encryptByte(p[i])
		}
		n, err := w.w.Write(w.buf[:chunk])
		total += n
		if err != nil {
			return total, fmt.Errorf("write encrypted zip payload: %w", err)
		}
		if n < chunk {
			return total, fmt.Errorf("write encrypted zip payload: %w", io.ErrShortWrite)
		}
		p = p[chunk:]
	}
	return total, nil
}
