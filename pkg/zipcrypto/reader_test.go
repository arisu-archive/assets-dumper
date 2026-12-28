package zipcrypto_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"errors"
	"hash/crc32"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/pkg/zipcrypto"
)

type testCryptoKeys [3]uint32

func newTestCryptoKeys(password []byte) testCryptoKeys {
	k := testCryptoKeys{zipcrypto.Keys0, zipcrypto.Keys1, zipcrypto.Keys2}
	for _, b := range password {
		k.update(b)
	}
	return k
}

func (k *testCryptoKeys) update(p byte) {
	k[0] = crc32.IEEETable[(k[0]^uint32(p))&0xff] ^ (k[0] >> 8)
	k[1] += k[0] & 0xff
	k[1] = k[1]*134775813 + 1
	k[2] = crc32.IEEETable[(k[2]^uint32(byte(k[1]>>24)))&0xff] ^ (k[2] >> 8)
}

func (k *testCryptoKeys) encryptByte(p byte) byte {
	t := k[2] | 2
	stream := byte(((t * (t ^ 1)) >> 8) & 0xff)
	k.update(p)
	return p ^ stream
}

func encryptPayload(password, plain []byte, verifyByte byte) []byte {
	k := newTestCryptoKeys(password)
	out := make([]byte, 0, 12+len(plain))
	header := [12]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, verifyByte}
	for _, b := range header {
		out = append(out, k.encryptByte(b))
	}
	for _, b := range plain {
		out = append(out, k.encryptByte(b))
	}
	return out
}

type chunkedReader struct {
	data        []byte
	maxChunk    int
	eofWithData bool
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), len(r.data), r.maxChunk)
	copy(p[:n], r.data[:n])
	r.data = r.data[n:]
	if len(r.data) == 0 && r.eofWithData {
		return n, io.EOF
	}
	return n, nil
}

type partialErrReader struct {
	data []byte
	err  error
}

func (r *partialErrReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, r.err
}

func TestNewReaderShortReadsAndDeflate(t *testing.T) {
	t.Parallel()

	password := []byte("rb_01_EN0015_p01_d.zip")
	plain := make([]byte, 2048)
	for i := range plain {
		plain[i] = byte((i*37 + 13) & 0xff)
	}

	var deflated bytes.Buffer
	fw, err := flate.NewWriter(&deflated, flate.DefaultCompression)
	require.NoError(t, err)
	_, err = fw.Write(plain)
	require.NoError(t, err)
	require.NoError(t, fw.Close())

	crc := crc32.ChecksumIEEE(plain)
	verifyByte := byte(crc >> 24)
	encryptedRaw := encryptPayload(password, plain, verifyByte)
	encryptedDeflate := encryptPayload(password, deflated.Bytes(), verifyByte)
	fh := zip.FileHeader{
		Flags: zipcrypto.FlagIsEncrypted,
		CRC32: crc,
	}

	t.Run("valid control full read", func(t *testing.T) {
		t.Parallel()
		zr, openErr := zipcrypto.NewReader(fh, bytes.NewReader(encryptedRaw), password)
		require.NoError(t, openErr)
		got, readErr := io.ReadAll(zr)
		require.NoError(t, readErr)
		assert.Equal(t, plain, got)
	})

	t.Run("7-byte short reads into larger buffer match full read", func(t *testing.T) {
		t.Parallel()
		cr := &chunkedReader{data: encryptedRaw, maxChunk: 7, eofWithData: false}
		zr, openErr := zipcrypto.NewReader(fh, cr, password)
		require.NoError(t, openErr)

		buf := make([]byte, 64)
		var out bytes.Buffer
		for {
			n, readErr := zr.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if readErr == io.EOF {
				break
			}
			require.NoError(t, readErr)
		}
		assert.Equal(t, plain, out.Bytes())
	})

	t.Run("7-byte short reads with data+EOF through flate.NewReader", func(t *testing.T) {
		t.Parallel()
		cr := &chunkedReader{data: encryptedDeflate, maxChunk: 7, eofWithData: true}
		zr, openErr := zipcrypto.NewReader(fh, cr, password)
		require.NoError(t, openErr)

		fr := flate.NewReader(zr)
		defer func() {
			require.NoError(t, fr.Close())
		}()

		got, readErr := io.ReadAll(fr)
		require.NoError(t, readErr)
		assert.Equal(t, plain, got)
	})
}

func TestReadDecryptsTailReturnedWithEOF(t *testing.T) {
	t.Parallel()

	password := []byte("secret-password")
	plain := []byte("tail-bytes-returned-alongside-io-EOF")
	crc := crc32.ChecksumIEEE(plain)
	encrypted := encryptPayload(password, plain, byte(crc>>24))
	fh := zip.FileHeader{
		Flags: zipcrypto.FlagIsEncrypted,
		CRC32: crc,
	}

	cr := &chunkedReader{data: encrypted, maxChunk: 12, eofWithData: true}
	zr, err := zipcrypto.NewReader(fh, cr, password)
	require.NoError(t, err)

	buf := make([]byte, 64)
	var out bytes.Buffer
	sawDataWithEOF := false
	for {
		n, readErr := zr.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if readErr != nil {
			require.Equal(t, io.EOF, readErr, "io.EOF must be returned unwrapped")
			if n > 0 {
				sawDataWithEOF = true
			}
			break
		}
	}
	assert.True(t, sawDataWithEOF)
	assert.Equal(t, plain, out.Bytes())
}

func TestReadWrapsNonEOFErrorAndDecryptsPartialBytes(t *testing.T) {
	t.Parallel()

	password := []byte("secret-password")
	plain := []byte("hello world")
	crc := crc32.ChecksumIEEE(plain)
	encrypted := encryptPayload(password, plain, byte(crc>>24))
	fh := zip.FileHeader{
		Flags: zipcrypto.FlagIsEncrypted,
		CRC32: crc,
	}

	sentinel := errors.New("disk read failed")
	// Feed the 12-byte header cleanly, then return partial ciphertext with sentinel error.
	src := io.MultiReader(
		bytes.NewReader(encrypted[:12]),
		&partialErrReader{data: encrypted[12 : 12+5], err: sentinel},
	)

	zr, err := zipcrypto.NewReader(fh, src, password)
	require.NoError(t, err)

	buf := make([]byte, 16)
	n, readErr := zr.Read(buf)
	require.ErrorIs(t, readErr, sentinel)
	require.NotErrorIs(t, readErr, io.EOF)
	assert.Equal(t, 5, n)
	assert.Equal(t, plain[:5], buf[:n])
}

func TestNewReaderValidation(t *testing.T) {
	t.Parallel()

	t.Run("unencrypted header returns ErrNotEncrypted", func(t *testing.T) {
		t.Parallel()
		_, err := zipcrypto.NewReader(zip.FileHeader{Flags: 0}, bytes.NewReader(nil), []byte("pw"))
		require.ErrorIs(t, err, zipcrypto.ErrNotEncrypted)
	})

	t.Run("wrong password returns ErrInvalidPassword", func(t *testing.T) {
		t.Parallel()
		plain := []byte("payload")
		crc := crc32.ChecksumIEEE(plain)
		encrypted := encryptPayload([]byte("right"), plain, byte(crc>>24))
		fh := zip.FileHeader{Flags: zipcrypto.FlagIsEncrypted, CRC32: crc}
		_, err := zipcrypto.NewReader(fh, bytes.NewReader(encrypted), []byte("wrong"))
		require.ErrorIs(t, err, zipcrypto.ErrInvalidPassword)
	})

	t.Run("truncated encryption header fails", func(t *testing.T) {
		t.Parallel()
		fh := zip.FileHeader{Flags: zipcrypto.FlagIsEncrypted, CRC32: 0x12345678}
		_, err := zipcrypto.NewReader(fh, bytes.NewReader([]byte{1, 2, 3, 4, 5}), []byte("pw"))
		require.Error(t, err)
	})

	t.Run("data descriptor uses ModifiedTime high byte", func(t *testing.T) {
		t.Parallel()
		password := []byte("descriptor-pw")
		plain := []byte("descriptor-body")
		modTime := uint16(0xab34)
		encrypted := encryptPayload(password, plain, byte(modTime>>8))
		fh := zip.FileHeader{
			Flags:        zipcrypto.FlagIsEncrypted | zipcrypto.FlagHasDataDescriptor,
			ModifiedTime: modTime, //nolint:staticcheck // ZipCrypto spec uses ModifiedTime with data descriptor.
			CRC32:        0x00000000,
		}
		zr, err := zipcrypto.NewReader(fh, bytes.NewReader(encrypted), password)
		require.NoError(t, err)
		got, err := io.ReadAll(zr)
		require.NoError(t, err)
		assert.Equal(t, plain, got)
	})
}
