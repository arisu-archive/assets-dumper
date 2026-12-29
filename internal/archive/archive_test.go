package archive_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/archive"
)

type testCryptoKeys [3]uint32

func newTestCryptoKeys(password []byte) testCryptoKeys {
	k := testCryptoKeys{archive.Keys0, archive.Keys1, archive.Keys2}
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
	out := make([]byte, 0, archive.ZipCryptoHeaderSize+len(plain))
	header := [archive.ZipCryptoHeaderSize]byte{
		0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, verifyByte,
	}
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

type recordCloser struct {
	id    int
	order *[]int
	err   error
}

func (c *recordCloser) Close() error {
	*c.order = append(*c.order, c.id)
	return c.err
}

func TestZipCryptoReaderShortReadsAndDeflate(t *testing.T) {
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
		Flags: archive.FlagIsEncrypted,
		CRC32: crc,
	}

	t.Run("valid control full read", func(t *testing.T) {
		t.Parallel()
		zr, openErr := archive.NewZipCryptoReader(fh, bytes.NewReader(encryptedRaw), password)
		require.NoError(t, openErr)
		got, readErr := io.ReadAll(zr)
		require.NoError(t, readErr)
		assert.Equal(t, plain, got)
	})

	t.Run("7-byte short reads match full read", func(t *testing.T) {
		t.Parallel()
		cr := &chunkedReader{data: encryptedRaw, maxChunk: 7, eofWithData: false}
		zr, openErr := archive.NewZipCryptoReader(fh, cr, password)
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

	t.Run("7-byte short reads with data+EOF through flate", func(t *testing.T) {
		t.Parallel()
		cr := &chunkedReader{data: encryptedDeflate, maxChunk: 7, eofWithData: true}
		zr, openErr := archive.NewZipCryptoReader(fh, cr, password)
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

func TestZipCryptoReaderEOFAndPartialError(t *testing.T) {
	t.Parallel()

	t.Run("decrypts tail returned alongside unwrapped EOF", func(t *testing.T) {
		t.Parallel()
		password := []byte("secret-password")
		plain := []byte("tail-bytes-returned-alongside-io-EOF")
		crc := crc32.ChecksumIEEE(plain)
		encrypted := encryptPayload(password, plain, byte(crc>>24))
		fh := zip.FileHeader{Flags: archive.FlagIsEncrypted, CRC32: crc}

		cr := &chunkedReader{data: encrypted, maxChunk: 12, eofWithData: true}
		zr, err := archive.NewZipCryptoReader(fh, cr, password)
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
				require.Equal(t, io.EOF, readErr)
				if n > 0 {
					sawDataWithEOF = true
				}
				break
			}
		}
		assert.True(t, sawDataWithEOF)
		assert.Equal(t, plain, out.Bytes())
	})

	t.Run("wraps non-EOF error and decrypts partial bytes", func(t *testing.T) {
		t.Parallel()
		password := []byte("secret-password")
		plain := []byte("hello world")
		crc := crc32.ChecksumIEEE(plain)
		encrypted := encryptPayload(password, plain, byte(crc>>24))
		fh := zip.FileHeader{Flags: archive.FlagIsEncrypted, CRC32: crc}

		sentinel := errors.New("disk read failed")
		hdrSize := archive.ZipCryptoHeaderSize
		src := io.MultiReader(
			bytes.NewReader(encrypted[:hdrSize]),
			&partialErrReader{data: encrypted[hdrSize : hdrSize+5], err: sentinel},
		)

		zr, err := archive.NewZipCryptoReader(fh, src, password)
		require.NoError(t, err)

		buf := make([]byte, 16)
		n, readErr := zr.Read(buf)
		require.ErrorIs(t, readErr, sentinel)
		require.NotErrorIs(t, readErr, io.EOF)
		assert.Equal(t, 5, n)
		assert.Equal(t, plain[:5], buf[:n])
	})
}

func TestZipCryptoReaderValidation(t *testing.T) {
	t.Parallel()

	_, err := archive.NewZipCryptoReader(zip.FileHeader{Flags: 0}, bytes.NewReader(nil), []byte("pw"))
	require.ErrorIs(t, err, archive.ErrNotEncrypted)

	plain := []byte("payload")
	crc := crc32.ChecksumIEEE(plain)
	encrypted := encryptPayload([]byte("right"), plain, byte(crc>>24))
	fh := zip.FileHeader{Flags: archive.FlagIsEncrypted, CRC32: crc}
	_, err = archive.NewZipCryptoReader(fh, bytes.NewReader(encrypted), []byte("wrong"))
	require.ErrorIs(t, err, archive.ErrInvalidPassword)

	_, err = archive.NewZipCryptoReader(fh, bytes.NewReader([]byte{1, 2, 3}), []byte("right"))
	require.Error(t, err)

	modTime := uint16(0xab34)
	ddEncrypted := encryptPayload([]byte("descriptor-pw"), []byte("descriptor-body"), byte(modTime>>8))
	ddHeader := zip.FileHeader{
		Flags:        archive.FlagIsEncrypted | archive.FlagHasDataDescriptor,
		ModifiedTime: modTime, //nolint:staticcheck // ZipCrypto uses ModifiedTime with data descriptor.
		CRC32:        0,
	}
	zr, openErr := archive.NewZipCryptoReader(ddHeader, bytes.NewReader(ddEncrypted), []byte("descriptor-pw"))
	require.NoError(t, openErr)
	got, readErr := io.ReadAll(zr)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("descriptor-body"), got)
}

func TestZipCryptoWriterRoundTripAndImmutability(t *testing.T) {
	t.Parallel()

	_, err := archive.NewZipCryptoWriter(&bytes.Buffer{}, nil, 0)
	require.ErrorIs(t, err, archive.ErrEmptyPassword)

	// Payload larger than internal 4KB chunk buffer exercises multi-chunk streaming.
	plain := make([]byte, 10*1024+137)
	for i := range plain {
		plain[i] = byte((i*73 + 19) & 0xff)
	}
	originalCopy := bytes.Clone(plain)
	password := []byte("Excel.zip-password")
	crc := crc32.ChecksumIEEE(plain)

	var cipherBuf bytes.Buffer
	zw, err := archive.NewZipCryptoWriter(&cipherBuf, password, byte(crc>>24))
	require.NoError(t, err)
	n, err := zw.Write(plain)
	require.NoError(t, err)
	assert.Equal(t, len(plain), n)
	// Caller buffer must never be mutated.
	assert.Equal(t, originalCopy, plain)

	fh := zip.FileHeader{Flags: archive.FlagIsEncrypted, CRC32: crc}
	zr, err := archive.NewZipCryptoReader(fh, bytes.NewReader(cipherBuf.Bytes()), password)
	require.NoError(t, err)
	got, err := io.ReadAll(zr)
	require.NoError(t, err)
	assert.Equal(t, originalCopy, got)
}

type testArchiveSpec struct {
	password []byte
	store    []byte
	deflate  []byte
	plain    []byte
}

func buildTestZipArchive(t *testing.T, spec testArchiveSpec) *zip.Reader {
	t.Helper()
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name:   "store.bytes",
		Method: zip.Store,
	}, spec.store, spec.password))
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name:   "deflate.bytes",
		Method: zip.Deflate,
	}, spec.deflate, spec.password))
	pw, err := zw.Create("plain.txt")
	require.NoError(t, err)
	_, err = pw.Write(spec.plain)
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	require.NoError(t, err)
	require.Len(t, zr.File, 3)
	return zr
}

func TestWriteEncryptedEntryAndOpenVerifiedEntry(t *testing.T) {
	t.Parallel()

	password := []byte("table-zip-password")
	storePayload := []byte("stored-encrypted-bytes-12345")
	deflatePayload := bytes.Repeat([]byte("deflated-encrypted-table-payload-"), 128)
	plainPayload := []byte("unencrypted-plain-entry")
	zr := buildTestZipArchive(t, testArchiveSpec{
		password: password,
		store:    storePayload,
		deflate:  deflatePayload,
		plain:    plainPayload,
	})

	rc, err := archive.OpenVerifiedEntry(zr.File[0], password, true)
	require.NoError(t, err)
	gotStore, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.Equal(t, storePayload, gotStore)

	rc, err = archive.OpenVerifiedEntry(zr.File[1], password, true)
	require.NoError(t, err)
	gotDeflate, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.Equal(t, deflatePayload, gotDeflate)

	wrongRC, wrongErr := archive.OpenVerifiedEntry(zr.File[0], []byte("wrong-password"), true)
	if wrongErr == nil {
		_, wrongErr = io.ReadAll(wrongRC)
		_ = wrongRC.Close()
	}
	require.ErrorIs(t, wrongErr, archive.ErrZipIntegrity)

	_, err = archive.OpenVerifiedEntry(zr.File[2], password, true)
	require.ErrorIs(t, err, archive.ErrNotEncrypted)

	rc, err = archive.OpenVerifiedEntry(zr.File[2], nil, false)
	require.NoError(t, err)
	gotPlain, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.Equal(t, plainPayload, gotPlain)
}

func TestRepackPreservesUnmodifiedEntryRawBytes(t *testing.T) {
	t.Parallel()

	password := []byte("table-zip-password")
	storePayload := []byte("stored-encrypted-bytes-12345")
	deflatePayload := bytes.Repeat([]byte("deflated-encrypted-table-payload-"), 128)
	zr := buildTestZipArchive(t, testArchiveSpec{
		password: password,
		store:    storePayload,
		deflate:  deflatePayload,
		plain:    []byte("plain"),
	})

	origRawReader, err := zr.File[0].OpenRaw()
	require.NoError(t, err)
	origStoreRaw, err := io.ReadAll(origRawReader)
	require.NoError(t, err)

	updatedDeflate := []byte("updated-deflate-table-content")
	var repackedBuf bytes.Buffer
	rw := zip.NewWriter(&repackedBuf)
	require.NoError(t, rw.Copy(zr.File[0]))
	require.NoError(t, archive.WriteEncryptedEntry(rw, zr.File[1].FileHeader, updatedDeflate, password))
	require.NoError(t, rw.Close())

	repackedReader, err := zip.NewReader(bytes.NewReader(repackedBuf.Bytes()), int64(repackedBuf.Len()))
	require.NoError(t, err)

	newRawReader, err := repackedReader.File[0].OpenRaw()
	require.NoError(t, err)
	newStoreRaw, err := io.ReadAll(newRawReader)
	require.NoError(t, err)
	assert.Equal(t, origStoreRaw, newStoreRaw)

	rc, err := archive.OpenVerifiedEntry(repackedReader.File[1], password, true)
	require.NoError(t, err)
	gotUpdated, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.Equal(t, updatedDeflate, gotUpdated)
}

func TestOpenVerifiedEntryRejectsCorruptCRCAndTrailingBytes(t *testing.T) {
	t.Parallel()

	password := []byte("pw")
	plain := []byte("hello integrity verification")

	t.Run("CRC mismatch rejected at EOF", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		badCRC := crc32.ChecksumIEEE(plain) ^ 0x000000ff // keep top byte matching checkByte!
		fh := &zip.FileHeader{
			Name:               "badcrc.bytes",
			Method:             zip.Store,
			Flags:              archive.FlagIsEncrypted,
			CRC32:              badCRC,
			UncompressedSize64: uint64(len(plain)),
			CompressedSize64:   uint64(archive.ZipCryptoHeaderSize + len(plain)),
		}
		rawW, err := zw.CreateRaw(fh)
		require.NoError(t, err)
		_, err = rawW.Write(encryptPayload(password, plain, byte(badCRC>>24)))
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		require.NoError(t, err)

		rc, err := archive.OpenVerifiedEntry(zr.File[0], password, true)
		require.NoError(t, err)
		_, err = io.ReadAll(rc)
		require.ErrorIs(t, err, archive.ErrZipIntegrity)
	})

	t.Run("trailing compressed bytes after deflate stream rejected", func(t *testing.T) {
		t.Parallel()
		var deflated bytes.Buffer
		fw, err := flate.NewWriter(&deflated, flate.DefaultCompression)
		require.NoError(t, err)
		_, err = fw.Write(plain)
		require.NoError(t, err)
		require.NoError(t, fw.Close())
		deflated.Write([]byte{0xde, 0xad, 0xbe, 0xef})

		crc := crc32.ChecksumIEEE(plain)
		encrypted := encryptPayload(password, deflated.Bytes(), byte(crc>>24))

		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		fh := &zip.FileHeader{
			Name:               "trailing.bytes",
			Method:             zip.Deflate,
			Flags:              archive.FlagIsEncrypted,
			CRC32:              crc,
			UncompressedSize64: uint64(len(plain)),
			CompressedSize64:   uint64(len(encrypted)),
		}
		rawW, err := zw.CreateRaw(fh)
		require.NoError(t, err)
		_, err = rawW.Write(encrypted)
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		require.NoError(t, err)

		rc, err := archive.OpenVerifiedEntry(zr.File[0], password, true)
		require.NoError(t, err)
		_, err = io.ReadAll(rc)
		require.ErrorIs(t, err, archive.ErrZipIntegrity)
		require.NoError(t, rc.Close())
	})
}

func TestOpenVerifiedEntryPlainDeflateDataDescriptor(t *testing.T) {
	t.Parallel()

	plain := []byte("hello integrity verification")

	validZip := buildPlainDeflateDescriptorZip(t, descriptorZipSpec{name: "desc.bin", plain: plain})
	zr, err := zip.NewReader(bytes.NewReader(validZip), int64(len(validZip)))
	require.NoError(t, err)
	require.True(t, archive.HasDataDescriptor(zr.File[0].Flags))

	rc, err := archive.OpenVerifiedEntry(zr.File[0], nil, false)
	require.NoError(t, err)
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.Equal(t, plain, got)

	trailingZip := buildPlainDeflateDescriptorZip(t, descriptorZipSpec{
		name:     "desc-tail.bin",
		plain:    plain,
		trailing: []byte{0x42},
	})
	tzr, err := zip.NewReader(bytes.NewReader(trailingZip), int64(len(trailingZip)))
	require.NoError(t, err)
	trc, err := archive.OpenVerifiedEntry(tzr.File[0], nil, false)
	require.NoError(t, err)
	_, err = io.ReadAll(trc)
	require.ErrorIs(t, err, archive.ErrZipIntegrity)
	require.NoError(t, trc.Close())

	badDescZip := buildPlainDeflateDescriptorZip(t, descriptorZipSpec{
		name:       "desc-crc.bin",
		plain:      plain,
		descCRCXOR: 0x00000001,
	})
	bzr, err := zip.NewReader(bytes.NewReader(badDescZip), int64(len(badDescZip)))
	require.NoError(t, err)
	brc, err := archive.OpenVerifiedEntry(bzr.File[0], nil, false)
	require.NoError(t, err)
	_, err = io.ReadAll(brc)
	require.ErrorIs(t, err, archive.ErrZipIntegrity)
	require.NoError(t, brc.Close())
}

type descriptorZipSpec struct {
	name       string
	plain      []byte
	trailing   []byte
	descCRCXOR uint32
}

type descriptorHeaderInfo struct {
	name     string
	comp     []byte
	crc      uint32
	descCRC  uint32
	plainLen uint32
}

func buildPlainDeflateDescriptorZip(t *testing.T, spec descriptorZipSpec) []byte {
	t.Helper()
	var deflated bytes.Buffer
	fw, err := flate.NewWriter(&deflated, flate.DefaultCompression)
	require.NoError(t, err)
	_, err = fw.Write(spec.plain)
	require.NoError(t, err)
	require.NoError(t, fw.Close())
	deflated.Write(spec.trailing)

	comp := deflated.Bytes()
	crc := crc32.ChecksumIEEE(spec.plain)
	info := descriptorHeaderInfo{
		name:     spec.name,
		comp:     comp,
		crc:      crc,
		descCRC:  crc ^ spec.descCRCXOR,
		plainLen: uint32(len(spec.plain)),
	}
	var out bytes.Buffer
	writeLocalDescriptorHeader(&out, info)
	cdOffset := uint32(out.Len())
	writeCentralDescriptorHeader(&out, info)
	cdSize := uint32(out.Len()) - cdOffset
	writeEndOfCentralDir(&out, cdSize, cdOffset)
	return out.Bytes()
}

func writeLocalDescriptorHeader(out *bytes.Buffer, info descriptorHeaderInfo) {
	writeU32(out, 0x04034b50)
	writeU16(out, 20)
	writeU16(out, archive.FlagHasDataDescriptor)
	writeU16(out, zip.Deflate)
	writeU16(out, 0)
	writeU16(out, 0)
	writeU32(out, 0)
	writeU32(out, 0)
	writeU32(out, 0)
	writeU16(out, uint16(len(info.name)))
	writeU16(out, 0)
	out.WriteString(info.name)
	out.Write(info.comp)
	writeU32(out, 0x08074b50)
	writeU32(out, info.descCRC)
	writeU32(out, uint32(len(info.comp)))
	writeU32(out, info.plainLen)
}

func writeCentralDescriptorHeader(out *bytes.Buffer, info descriptorHeaderInfo) {
	writeU32(out, 0x02014b50)
	writeU16(out, 20)
	writeU16(out, 20)
	writeU16(out, archive.FlagHasDataDescriptor)
	writeU16(out, zip.Deflate)
	writeU16(out, 0)
	writeU16(out, 0)
	writeU32(out, info.crc)
	writeU32(out, uint32(len(info.comp)))
	writeU32(out, info.plainLen)
	writeU16(out, uint16(len(info.name)))
	writeU16(out, 0)
	writeU16(out, 0)
	writeU16(out, 0)
	writeU16(out, 0)
	writeU32(out, 0)
	writeU32(out, 0)
	out.WriteString(info.name)
}

func writeEndOfCentralDir(out *bytes.Buffer, cdSize, cdOffset uint32) {
	writeU32(out, 0x06054b50)
	writeU16(out, 0)
	writeU16(out, 0)
	writeU16(out, 1)
	writeU16(out, 1)
	writeU32(out, cdSize)
	writeU32(out, cdOffset)
	writeU16(out, 0)
}

func writeU16(b *bytes.Buffer, v uint16) {
	var tmp [2]byte
	binary.LittleEndian.PutUint16(tmp[:], v)
	b.Write(tmp[:])
}

func writeU32(b *bytes.Buffer, v uint32) {
	var tmp [4]byte
	binary.LittleEndian.PutUint32(tmp[:], v)
	b.Write(tmp[:])
}

func TestIsNestedPatchPackAndMultiCloser(t *testing.T) {
	t.Parallel()

	var outerBuf bytes.Buffer
	zw := zip.NewWriter(&outerBuf)
	w, err := zw.Create("inner.zip")
	require.NoError(t, err)
	_, err = w.Write([]byte("zip"))
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	outerReader, err := zip.NewReader(bytes.NewReader(outerBuf.Bytes()), int64(outerBuf.Len()))
	require.NoError(t, err)
	assert.True(t, archive.IsNestedPatchPack("some.zip", outerReader))
	assert.True(t, archive.IsNestedPatchPack("TablePatchPack_001.zip", &zip.Reader{}))

	var regularBuf bytes.Buffer
	rzw := zip.NewWriter(&regularBuf)
	rw, err := rzw.Create("table.bytes")
	require.NoError(t, err)
	_, err = rw.Write([]byte("bytes"))
	require.NoError(t, err)
	require.NoError(t, rzw.Close())

	regularReader, err := zip.NewReader(bytes.NewReader(regularBuf.Bytes()), int64(regularBuf.Len()))
	require.NoError(t, err)
	assert.False(t, archive.IsNestedPatchPack("Excel.zip", regularReader))

	var order []int
	errA := errors.New("close a")
	errB := errors.New("close b")
	mc := archive.NewMultiCloser(2)
	mc.Add(&recordCloser{id: 1, order: &order, err: errA})
	mc.Add(&recordCloser{id: 2, order: &order, err: errB})
	mc.Add(nil)
	closeErr := mc.Close()
	assert.Equal(t, []int{2, 1}, order)
	require.ErrorIs(t, closeErr, errA)
	require.ErrorIs(t, closeErr, errB)
}
