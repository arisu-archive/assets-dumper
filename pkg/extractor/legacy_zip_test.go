package extractor_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"hash/crc32"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

type rawZipEntrySpec struct {
	name             string
	plain            []byte
	method           uint16
	encrypted        bool
	password         []byte
	overrideCRC      *uint32
	overrideSize     *uint64
	extraCipherBytes []byte
	flipCipherOffset int // < 0 means no flip
}

func compressEntryPayload(t *testing.T, method uint16, plain []byte) []byte {
	t.Helper()
	switch method {
	case zip.Store:
		return append([]byte(nil), plain...)
	case zip.Deflate:
		var compressed bytes.Buffer
		fw, err := flate.NewWriter(&compressed, flate.DefaultCompression)
		require.NoError(t, err)
		_, err = fw.Write(plain)
		require.NoError(t, err)
		require.NoError(t, fw.Close())
		return compressed.Bytes()
	default:
		t.Fatalf("unsupported test zip method: %d", method)
		return nil
	}
}

func encryptEntryPayload(t *testing.T, payload, password []byte, crc uint32) []byte {
	t.Helper()
	keys := newTestZipCryptoKeys(password)
	encrypted := make([]byte, 0, 12+len(payload))
	header := [12]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, byte(crc >> 24)}
	for _, b := range header {
		encrypted = append(encrypted, keys.encryptByte(b))
	}
	for _, b := range payload {
		encrypted = append(encrypted, keys.encryptByte(b))
	}
	return encrypted
}

func buildCustomZipFixture(t *testing.T, zipPath string, specs []rawZipEntrySpec) {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, spec := range specs {
		payload := compressEntryPayload(t, spec.method, spec.plain)

		crc := crc32.ChecksumIEEE(spec.plain)
		if spec.overrideCRC != nil {
			crc = *spec.overrideCRC
		}
		uncompSize := uint64(len(spec.plain))
		if spec.overrideSize != nil {
			uncompSize = *spec.overrideSize
		}

		var flags uint16
		rawBody := payload
		if spec.encrypted {
			flags = 0x01
			pw := spec.password
			if len(pw) == 0 {
				pw = fbsutils.CreateZipPassword(filepath.Base(zipPath))
			}
			rawBody = encryptEntryPayload(t, payload, pw, crc)
			if spec.flipCipherOffset >= 0 {
				idx := 12 + spec.flipCipherOffset
				require.Less(t, idx, len(rawBody))
				rawBody[idx] ^= 0x01
			}
		}
		if len(spec.extraCipherBytes) > 0 {
			rawBody = append(rawBody, spec.extraCipherBytes...)
		}

		fh := &zip.FileHeader{
			Name:               spec.name,
			Method:             spec.method,
			Flags:              flags,
			CRC32:              crc,
			CompressedSize64:   uint64(len(rawBody)),
			UncompressedSize64: uncompSize,
		}
		rawWriter, err := zw.CreateRaw(fh)
		require.NoError(t, err)
		_, err = rawWriter.Write(rawBody)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0o600))
}

func setDefaultLogger(t *testing.T, logger *slog.Logger) {
	t.Helper()
	prevDefault := slog.Default()
	prevLogWriter := log.Writer()
	prevLogFlags := log.Flags()
	prevLogPrefix := log.Prefix()
	t.Cleanup(func() {
		slog.SetDefault(prevDefault)
		log.SetOutput(prevLogWriter)
		log.SetFlags(prevLogFlags)
		log.SetPrefix(prevLogPrefix)
	})
	slog.SetDefault(logger)
}

func TestLegacyZipValidControlAndNoKeyLogging(t *testing.T) {
	var logBuf bytes.Buffer
	setDefaultLogger(t, slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	srcDir := t.TempDir()
	outDir := t.TempDir()

	hexaPath := filepath.Join(srcDir, "HexaMap.zip")
	hexaPayload := []byte(`{"map_id":1001,"tiles":[1,2,3]}`)
	writeEncryptedZipFixture(t, hexaPath, map[string][]byte{
		"hexamap_1001.json": hexaPayload,
	})

	storePath := filepath.Join(srcDir, "Battle.zip")
	storePayload := []byte(`{"obstacle":true}`)
	buildCustomZipFixture(t, storePath, []rawZipEntrySpec{
		{
			name:             "obstacledata_memorypack.json",
			plain:            storePayload,
			method:           zip.Store,
			encrypted:        true,
			flipCipherOffset: -1,
		},
	})
	zr, err := zip.OpenReader(storePath)
	require.NoError(t, err)
	require.Len(t, zr.File, 1)
	assert.Equal(t, zip.Store, zr.File[0].Method, "fixture must genuinely exercise encrypted Store")
	require.NoError(t, zr.Close())

	client := extractor.New(resourceapi.ServerJapan)
	require.NoError(t, client.Extract(context.Background(), hexaPath, outDir))
	require.NoError(t, client.Extract(context.Background(), storePath, outDir))

	gotHexa, err := os.ReadFile(filepath.Join(outDir, "HexaMap", "hexamap_1001.json"))
	require.NoError(t, err)
	assert.Equal(t, hexaPayload, gotHexa)

	gotBattle, err := os.ReadFile(filepath.Join(outDir, "Battle", "obstacledata_memorypack.json"))
	require.NoError(t, err)
	assert.Equal(t, storePayload, gotBattle)

	assert.NotContains(t, logBuf.String(), string(fbsutils.CreateZipPassword("HexaMap.zip")))
	assert.NotContains(t, logBuf.String(), string(fbsutils.CreateZipPassword("Battle.zip")))
}

func TestLegacyZipRejectsCorruptCiphertext(t *testing.T) {
	t.Parallel()

	t.Run("HexaMap flipped byte fails without partial output", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		hexaPath := filepath.Join(srcDir, "HexaMap.zip")
		payload := bytes.Repeat([]byte(`{"tile":1234567890}`), 64)
		buildCustomZipFixture(t, hexaPath, []rawZipEntrySpec{
			{
				name:             "hexamap_corrupt.json",
				plain:            payload,
				method:           zip.Deflate,
				encrypted:        true,
				flipCipherOffset: 10,
			},
		})

		client := extractor.New(resourceapi.ServerJapan)
		err := client.Extract(context.Background(), hexaPath, outDir)
		require.ErrorIs(t, err, extractor.ErrZipIntegrity)

		_, statErr := os.Stat(filepath.Join(outDir, "HexaMap", "hexamap_corrupt.json"))
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("Excel FlatData flipped byte fails instead of skipping", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		excelPath := filepath.Join(srcDir, "Excel.zip")

		emojiTable := &planaflatdata.CharacterDialogEmojiExcelTableDto{
			DataList: []planaflatdata.CharacterDialogEmojiExcelDto{
				{GroupID: 1, DialogType: "Talk", LocalizeJp: "hello_world_test_payload"},
				{GroupID: 2, DialogType: "Talk", LocalizeJp: "second_row_for_longer_stream"},
			},
		}
		emojiBytes, err := emojiTable.Marshal()
		require.NoError(t, err)
		xored := xorEncryptFlatData(emojiTable.FlatDataName(), emojiBytes)

		buildCustomZipFixture(t, excelPath, []rawZipEntrySpec{
			{
				name:             "characterdialogemojiexceltable.bytes",
				plain:            xored,
				method:           zip.Deflate,
				encrypted:        true,
				flipCipherOffset: 8,
			},
		})

		client := extractor.New(resourceapi.ServerJapan)
		err = client.Extract(context.Background(), excelPath, outDir)
		require.ErrorIs(t, err, extractor.ErrZipIntegrity)
	})
}

func TestLegacyZipRejectsForgedHeaderAndPathEscape(t *testing.T) {
	t.Parallel()

	payload := []byte(`{"ok":true}`)
	realCRC := crc32.ChecksumIEEE(payload)
	badCRC := realCRC ^ 0x000000ff
	badSmall := uint64(len(payload) - 2)
	badLarge := uint64(len(payload) + 10)

	cases := []struct {
		name string
		spec rawZipEntrySpec
	}{
		{
			name: "bad_crc32",
			spec: rawZipEntrySpec{
				name: "entry.json", plain: payload, method: zip.Deflate,
				encrypted: true, overrideCRC: &badCRC, flipCipherOffset: -1,
			},
		},
		{
			name: "forged_smaller_size",
			spec: rawZipEntrySpec{
				name: "entry.json", plain: payload, method: zip.Deflate,
				encrypted: true, overrideSize: &badSmall, flipCipherOffset: -1,
			},
		},
		{
			name: "forged_larger_size",
			spec: rawZipEntrySpec{
				name: "entry.json", plain: payload, method: zip.Deflate,
				encrypted: true, overrideSize: &badLarge, flipCipherOffset: -1,
			},
		},
		{
			name: "overstated_compressed_size_deflate",
			spec: rawZipEntrySpec{
				name: "entry.json", plain: payload, method: zip.Deflate,
				encrypted: true, extraCipherBytes: []byte{0x50}, flipCipherOffset: -1,
			},
		},
		{
			name: "overstated_compressed_size_store",
			spec: rawZipEntrySpec{
				name: "entry.json", plain: payload, method: zip.Store,
				encrypted: true, extraCipherBytes: []byte{0x50}, flipCipherOffset: -1,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srcDir := t.TempDir()
			outDir := t.TempDir()
			zipPath := filepath.Join(srcDir, "HexaMap.zip")
			buildCustomZipFixture(t, zipPath, []rawZipEntrySpec{tc.spec})

			client := extractor.New(resourceapi.ServerJapan)
			err := client.Extract(context.Background(), zipPath, outDir)
			require.ErrorIs(t, err, extractor.ErrZipIntegrity)

			_, statErr := os.Stat(filepath.Join(outDir, "HexaMap", "entry.json"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestLegacyZipRejectsDestinationCollisions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		entries map[string][]byte
	}{
		{
			name: "case_collision",
			entries: map[string][]byte{
				"tile.json": []byte(`{"a":1}`),
				"TILE.json": []byte(`{"b":2}`),
			},
		},
		{
			name: "extension_collision",
			entries: map[string][]byte{
				"tile.bytes": []byte(`{"a":1}`),
				"tile.json":  []byte(`{"b":2}`),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srcDir := t.TempDir()
			outDir := t.TempDir()
			zipPath := filepath.Join(srcDir, "HexaMap.zip")
			writeEncryptedZipFixture(t, zipPath, tc.entries)

			err := extractor.New(resourceapi.ServerJapan).Extract(context.Background(), zipPath, outDir)
			require.ErrorIs(t, err, extractor.ErrDestinationCollision)

			entries, readErr := os.ReadDir(outDir)
			require.NoError(t, readErr)
			assert.Empty(t, entries)
		})
	}
}

func TestLegacyZipRejectsZeroSizeFlatDataAndTraversal(t *testing.T) {
	t.Parallel()

	t.Run("zero declared size on FlatData returns ErrZipIntegrity without panicking", func(t *testing.T) {
		t.Parallel()
		emojiTable := &planaflatdata.CharacterDialogEmojiExcelTableDto{
			DataList: []planaflatdata.CharacterDialogEmojiExcelDto{
				{GroupID: 1, DialogType: "Talk", LocalizeJp: "zero_size_test"},
			},
		}
		emojiBytes, err := emojiTable.Marshal()
		require.NoError(t, err)
		xored := xorEncryptFlatData(emojiTable.FlatDataName(), emojiBytes)
		zero := uint64(0)

		for _, tc := range []struct {
			name  string
			plain []byte
		}{
			{name: "understated_nonempty_payload", plain: xored},
			{name: "truly_empty_flatdata", plain: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srcDir := t.TempDir()
				outDir := t.TempDir()
				excelPath := filepath.Join(srcDir, "Excel.zip")
				buildCustomZipFixture(t, excelPath, []rawZipEntrySpec{{
					name:             "characterdialogemojiexceltable.bytes",
					plain:            tc.plain,
					method:           zip.Deflate,
					encrypted:        true,
					overrideSize:     &zero,
					flipCipherOffset: -1,
				}})

				extractErr := extractor.New(resourceapi.ServerJapan).Extract(context.Background(), excelPath, outDir)
				require.ErrorIs(t, extractErr, extractor.ErrZipIntegrity)
				_, statErr := os.Stat(filepath.Join(outDir, "Excel", "characterdialogemojiexceltable.json"))
				require.ErrorIs(t, statErr, os.ErrNotExist)
			})
		}
	})

	t.Run("path traversal entry is rejected", func(t *testing.T) {
		t.Parallel()
		baseDir := t.TempDir()
		outDir := filepath.Join(baseDir, "out")
		srcDir := filepath.Join(baseDir, "src")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))

		zipPath := filepath.Join(srcDir, "HexaMap.zip")
		writeEncryptedZipFixture(t, zipPath, map[string][]byte{
			"../../escaped.json": []byte(`{"evil":true}`),
		})

		err := extractor.New(resourceapi.ServerJapan).Extract(context.Background(), zipPath, outDir)
		require.ErrorIs(t, err, extractor.ErrUnsafePath)

		_, statErr := os.Stat(filepath.Join(baseDir, "escaped.json"))
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})
}

func TestLegacyZipMixedCaseBytesAndAtomicPreflightFailure(t *testing.T) {
	t.Parallel()

	t.Run("mixed-case .BYTES entry stays raw bytes matching 311ad3f", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		excelPath := filepath.Join(srcDir, "Excel.zip")

		emojiTable := &planaflatdata.CharacterDialogEmojiExcelTableDto{
			DataList: []planaflatdata.CharacterDialogEmojiExcelDto{
				{GroupID: 1, DialogType: "Talk", LocalizeJp: "mixed_case_raw"},
			},
		}
		emojiBytes, err := emojiTable.Marshal()
		require.NoError(t, err)
		xored := xorEncryptFlatData(emojiTable.FlatDataName(), emojiBytes)

		writeEncryptedZipFixture(t, excelPath, map[string][]byte{
			"characterdialogemojiexceltable.BYTES": xored,
		})

		err = extractor.New(resourceapi.ServerJapan).Extract(context.Background(), excelPath, outDir)
		require.NoError(t, err)

		got, err := os.ReadFile(filepath.Join(outDir, "Excel", "characterdialogemojiexceltable.json"))
		require.NoError(t, err)
		assert.Equal(t, xored, got, "mixed-case .BYTES must not be decoded to JSON")
	})

	t.Run("unencrypted second entry does not overwrite pre-existing first output", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		existingDir := filepath.Join(outDir, "HexaMap")
		require.NoError(t, os.MkdirAll(existingDir, 0o755))
		existingPath := filepath.Join(existingDir, "first.json")
		sentinel := []byte(`{"preexisting":true}`)
		require.NoError(t, os.WriteFile(existingPath, sentinel, 0o600))

		zipPath := filepath.Join(srcDir, "HexaMap.zip")
		buildCustomZipFixture(t, zipPath, []rawZipEntrySpec{
			{
				name: "first.json", plain: []byte(`{"overwritten":true}`),
				method: zip.Deflate, encrypted: true, flipCipherOffset: -1,
			},
			{
				name: "second.json", plain: []byte(`{"plain":true}`),
				method: zip.Deflate, encrypted: false, flipCipherOffset: -1,
			},
		})

		err := extractor.New(resourceapi.ServerJapan).Extract(context.Background(), zipPath, outDir)
		require.Error(t, err)

		got, readErr := os.ReadFile(existingPath)
		require.NoError(t, readErr)
		assert.Equal(t, sentinel, got, "pre-existing first output must remain intact")
	})
}
