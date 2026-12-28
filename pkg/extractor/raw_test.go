package extractor_test

import (
	"archive/zip"
	"bytes"
	"context"
	"hash/crc32"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"

	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func buildEncryptedZipBytes(t *testing.T, passwordName string, entries map[string][]byte) []byte {
	t.Helper()
	tmpPath := filepath.Join(t.TempDir(), "leaf.zip")
	pw := fbsutils.CreateZipPassword(passwordName)
	specs := make([]rawZipEntrySpec, 0, len(entries))
	for name, plain := range entries {
		specs = append(specs, rawZipEntrySpec{
			name:             name,
			plain:            plain,
			method:           zip.Deflate,
			encrypted:        true,
			password:         pw,
			flipCipherOffset: -1,
		})
	}
	buildCustomZipFixture(t, tmpPath, specs)
	data, err := os.ReadFile(tmpPath)
	require.NoError(t, err)
	return data
}

func buildPlainPackZip(t *testing.T, packPath string, innerFiles map[string][]byte) (int64, uint32) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range innerFiles {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	data := buf.Bytes()
	require.NoError(t, os.WriteFile(packPath, data, 0o600))
	return int64(len(data)), crc32.ChecksumIEEE(data)
}

func assertNoRawSpoolLeaks(t *testing.T, tmpDir string) {
	t.Helper()
	entries, err := os.ReadDir(tmpDir)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(
			t,
			strings.HasPrefix(entry.Name(), "assets-dumper-raw-inner-"),
			"leftover raw inner spool file found: %s", entry.Name(),
		)
	}
}

func makeLeafArchive(name string, data []byte, includes ...string) resourceapi.Archive {
	return resourceapi.Archive{
		Name:     name,
		Size:     int64(len(data)),
		CRC32:    crc32.ChecksumIEEE(data),
		Includes: includes,
	}
}

func buildJapanRawFixture(t *testing.T, srcDir string) ([]resourceapi.Archive, map[string][]byte) {
	t.Helper()

	expected := map[string][]byte{
		"rawdata/ground/grid/rb_01_en0015_p01_d.bytes":     {0x10, 0x20, 0x30, 0x40, 0x50},
		"rawdata/ground/nodelayer/stage01_nodelayer.bytes": {0xaa, 0xbb, 0xcc, 0xdd},
		"rawdata/ground/stage/bytes/stage01.bytes":         {0x01, 0x02, 0x03, 0x04, 0x05, 0x06},
		"rawdata/ground/stage/bytes/260317.wlt":            []byte("%YAML 1.1\n--- !u!1 &1\nLightingDataAsset:\n"),
		"rawdata/rootmotion/aris_original.bytes":           []byte("flatbuffer-rootmotion-raw"),
		"rawdata/proprootmotion/prop_01.bytes":             []byte("flatbuffer-proprootmotion-raw"),
	}

	// Mixed-case catalog inner name vs lowercased outer pack entry name.
	innerGrid := buildEncryptedZipBytes(t, "rb_01_EN0015_p01_d.zip", map[string][]byte{
		"rb_01_en0015_p01_d.bytes": expected["rawdata/ground/grid/rb_01_en0015_p01_d.bytes"],
	})
	innerNode := buildEncryptedZipBytes(t, "Stage01_NodeLayer.zip", map[string][]byte{
		"stage01_nodelayer.bytes": expected["rawdata/ground/nodelayer/stage01_nodelayer.bytes"],
	})
	innerStage := buildEncryptedZipBytes(t, "Stage01.zip", map[string][]byte{
		"stage01.bytes": expected["rawdata/ground/stage/bytes/stage01.bytes"],
		"260317.wlt":    expected["rawdata/ground/stage/bytes/260317.wlt"],
	})
	packPath := filepath.Join(srcDir, "TablePatchPack_GroundGrid_00.zip")
	packSize, packCRC := buildPlainPackZip(t, packPath, map[string][]byte{
		"rb_01_en0015_p01_d.zip": innerGrid,
		"stage01_nodelayer.zip":  innerNode,
		"stage01.zip":            innerStage,
	})

	rmBytes := buildEncryptedZipBytes(t, "RootMotion.zip", map[string][]byte{
		"aris_original.bytes": expected["rawdata/rootmotion/aris_original.bytes"],
	})
	prmBytes := buildEncryptedZipBytes(t, "PropRootMotion.zip", map[string][]byte{
		"prop_01.bytes": expected["rawdata/proprootmotion/prop_01.bytes"],
	})
	modBytes := buildEncryptedZipBytes(t, "Module.zip", map[string][]byte{
		"mod_01.bytes": []byte("legacy-module"),
	})
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "RootMotion.zip"), rmBytes, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "PropRootMotion.zip"), prmBytes, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "Module.zip"), modBytes, 0o600))

	gridArchive := makeLeafArchive("rb_01_EN0015_p01_d.zip", innerGrid, "rawdata/ground/grid/rb_01_en0015_p01_d.bytes")
	archives := []resourceapi.Archive{
		{
			Name:  "TablePatchPack_GroundGrid_00.zip",
			Size:  packSize,
			CRC32: packCRC,
			Inner: []resourceapi.Archive{
				gridArchive,
				makeLeafArchive("Stage01_NodeLayer.zip", innerNode, "rawdata/ground/nodelayer/stage01_nodelayer.bytes"),
				makeLeafArchive(
					"Stage01.zip", innerStage,
					"rawdata/ground/stage/bytes/stage01.bytes",
					"rawdata/ground/stage/bytes/260317.wlt",
				),
			},
		},
		// Mirror JP TableCatalog where inner bundle also appears in top-level TableBundles.
		gridArchive,
		makeLeafArchive("RootMotion.zip", rmBytes, "rawdata/rootmotion/aris_original.bytes"),
		makeLeafArchive("PropRootMotion.zip", prmBytes, "rawdata/proprootmotion/prop_01.bytes"),
		makeLeafArchive("Module.zip", modBytes, "rawdata/ground/module/mod_01.bytes"),
	}
	return archives, expected
}

func TestCatalogRawExtractJapanNestedPackAndStandalone(t *testing.T) {
	spoolTmp := t.TempDir()
	t.Setenv("TMPDIR", spoolTmp)

	srcDir := t.TempDir()
	outDir := t.TempDir()
	archives, expected := buildJapanRawFixture(t, srcDir)

	client := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(archives))
	// Mutate caller slice after New to prove defensive cloning.
	archives[0].Name = "mutated.zip"
	archives[0].Inner[0].Name = "mutated_inner.zip"

	require.NoError(t, client.Extract(context.Background(), srcDir, outDir))
	assertNoRawSpoolLeaks(t, spoolTmp)

	for rel, want := range expected {
		got, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel)))
		require.NoError(t, err, "missing expected raw output %s", rel)
		assert.Equal(t, want, got, "content mismatch for %s", rel)
	}

	_, modStatErr := os.Stat(filepath.Join(outDir, "rawdata", "ground", "module"))
	require.ErrorIs(t, modStatErr, os.ErrNotExist)
}

func TestCatalogRawExtractGlobalSubdirectoriesAndSingleFile(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	outDir := t.TempDir()

	preloadDir := filepath.Join(srcDir, "Preload", "TableBundles")
	gameDataDir := filepath.Join(srcDir, "GameData", "TableBundles")
	require.NoError(t, os.MkdirAll(preloadDir, 0o755))
	require.NoError(t, os.MkdirAll(gameDataDir, 0o755))

	gridData := []byte("global-hod-grid")
	stageData := []byte("global-hod-stage")
	wltData := []byte("%YAML 1.1\n")

	hodGridZip := buildEncryptedZipBytes(t, "hod.zip", map[string][]byte{"hod.bytes": gridData})
	hodStageZip := buildEncryptedZipBytes(t, "hod_stage.zip", map[string][]byte{
		"hod.bytes":  stageData,
		"260317.wlt": wltData,
	})
	modZip := buildEncryptedZipBytes(t, "Module.zip", map[string][]byte{"m.bytes": []byte("skip")})

	require.NoError(t, os.WriteFile(filepath.Join(preloadDir, "hod.zip"), hodGridZip, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(gameDataDir, "hod_stage.zip"), hodStageZip, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(gameDataDir, "Module.zip"), modZip, 0o600))

	// Global TableBundle has Size == 0 and CRC32 populated.
	archives := []resourceapi.Archive{
		{
			Name: "hod.zip", CRC32: crc32.ChecksumIEEE(hodGridZip),
			Includes: []string{"rawdata/ground/grid/hod.bytes"},
		},
		{
			Name: "hod_stage.zip", CRC32: crc32.ChecksumIEEE(hodStageZip),
			Includes: []string{
				"rawdata/ground/stage/bytes/hod.bytes",
				"rawdata/ground/stage/bytes/260317.wlt",
			},
		},
		{
			Name: "Module.zip", CRC32: crc32.ChecksumIEEE(modZip),
			Includes: []string{"rawdata/ground/module/m.bytes"},
		},
	}

	client := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives))
	require.NoError(t, client.Extract(context.Background(), srcDir, outDir))

	gotGrid, err := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "grid", "hod.bytes"))
	require.NoError(t, err)
	assert.Equal(t, gridData, gotGrid)

	gotStage, err := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "hod.bytes"))
	require.NoError(t, err)
	assert.Equal(t, stageData, gotStage)

	gotWlt, err := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "260317.wlt"))
	require.NoError(t, err)
	assert.Equal(t, wltData, gotWlt)

	// Single-file extraction of Module.zip with --catalog must fail cleanly.
	err = client.Extract(context.Background(), filepath.Join(gameDataDir, "Module.zip"), t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)
}

func TestLegacyModeNestedPatchPackBehavior(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	srcDir := t.TempDir()
	innerZip := buildEncryptedZipBytes(t, "grid_01.zip", map[string][]byte{"grid_01.bytes": []byte("grid")})
	packPath := filepath.Join(srcDir, "TablePatchPack_GroundGrid_00.zip")
	buildPlainPackZip(t, packPath, map[string][]byte{"grid_01.zip": innerZip})

	hexaPayload := []byte(`{"id":1}`)
	hexaPath := filepath.Join(srcDir, "HexaMap.zip")
	writeEncryptedZipFixture(t, hexaPath, map[string][]byte{"hexamap_01.json": hexaPayload})

	client := extractor.New(resourceapi.ServerJapan)

	// Single-file nested pack without --catalog must return a clear error.
	singleOut := t.TempDir()
	err := client.Extract(context.Background(), packPath, singleOut)
	require.ErrorIs(t, err, extractor.ErrNestedPatchPack)
	entries, readErr := os.ReadDir(singleOut)
	require.NoError(t, readErr)
	assert.Empty(t, entries)

	// Directory mode without --catalog warns with --catalog hint, skips pack, and extracts HexaMap.zip.
	dirOut := t.TempDir()
	require.NoError(t, client.Extract(context.Background(), srcDir, dirOut))
	assert.Contains(t, logBuf.String(), "--catalog")

	gotHexa, err := os.ReadFile(filepath.Join(dirOut, "HexaMap", "hexamap_01.json"))
	require.NoError(t, err)
	assert.Equal(t, hexaPayload, gotHexa)
}

func TestLegacyModeUppercaseExtensionsRouteIdentically(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	srcDir := t.TempDir()
	innerZip := buildEncryptedZipBytes(t, "grid_01.zip", map[string][]byte{"grid_01.bytes": []byte("grid")})
	upperPackPath := filepath.Join(srcDir, "TablePatchPack_1.ZIP")
	buildPlainPackZip(t, upperPackPath, map[string][]byte{"grid_01.zip": innerZip})

	hexaPayload := []byte(`{"upper":true}`)
	upperHexaPath := filepath.Join(srcDir, "HEXAMAP.ZIP")
	writeEncryptedZipFixture(t, upperHexaPath, map[string][]byte{"hexamap_01.json": hexaPayload})

	client := extractor.New(resourceapi.ServerJapan)

	// Single-file uppercase .ZIP nested pack must return ErrNestedPatchPack.
	err := client.Extract(context.Background(), upperPackPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrNestedPatchPack)

	// Directory mode must warn with --catalog hint for TablePatchPack_1.ZIP and extract HEXAMAP.ZIP.
	dirOut := t.TempDir()
	require.NoError(t, client.Extract(context.Background(), srcDir, dirOut))
	assert.Contains(t, logBuf.String(), "--catalog")

	gotHexa, err := os.ReadFile(filepath.Join(dirOut, "HEXAMAP", "hexamap_01.json"))
	require.NoError(t, err)
	assert.Equal(t, hexaPayload, gotHexa)
}

func TestCatalogRawExtractGlobalZeroCRC(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	goodPayload := []byte{19, 2, 1, 255, 0, 46, 71}
	goodZip := buildEncryptedZipBytes(t, "GridOne.zip", map[string][]byte{"a.bytes": goodPayload})
	goodPath := filepath.Join(srcDir, "GridOne.zip")
	require.NoError(t, os.WriteFile(goodPath, goodZip, 0o600))

	archives := []resourceapi.Archive{{
		Name:     "GridOne.zip",
		Size:     0,
		CRC32:    0,
		Includes: []string{"rawdata/ground/grid/a.bytes"},
	}}
	outDir := t.TempDir()
	client := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives))
	require.NoError(t, client.Extract(context.Background(), srcDir, outDir))
	got, err := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "grid", "a.bytes"))
	require.NoError(t, err)
	assert.Equal(t, goodPayload, got)

	// Corrupt member inside Global CRC=0 archive must still fail with ErrZipIntegrity.
	badCRC := crc32.ChecksumIEEE(goodPayload) ^ 0x00000001
	badPath := filepath.Join(t.TempDir(), "GridOne.zip")
	buildCustomZipFixture(t, badPath, []rawZipEntrySpec{{
		name:             "a.bytes",
		plain:            goodPayload,
		method:           zip.Deflate,
		encrypted:        true,
		password:         fbsutils.CreateZipPassword("GridOne.zip"),
		overrideCRC:      &badCRC,
		flipCipherOffset: -1,
	}})
	badOut := t.TempDir()
	err = client.Extract(context.Background(), badPath, badOut)
	require.ErrorIs(t, err, extractor.ErrZipIntegrity)
	_, statErr := os.Stat(filepath.Join(badOut, "rawdata", "ground", "grid", "a.bytes"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestCatalogRawExtractJapanEnforcesSizeZero(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	innerZip := buildEncryptedZipBytes(t, "GridA.zip", map[string][]byte{"a.bytes": []byte("1234567")})
	standalonePath := filepath.Join(srcDir, "GridA.zip")
	require.NoError(t, os.WriteFile(standalonePath, innerZip, 0o600))

	packPath := filepath.Join(srcDir, "TablePatchPack_00.zip")
	packSize, packCRC := buildPlainPackZip(t, packPath, map[string][]byte{"grida.zip": innerZip})

	// Standalone Size=0 rejected on Japan.
	standaloneArchives := []resourceapi.Archive{{
		Name: "GridA.zip", Size: 0, CRC32: crc32.ChecksumIEEE(innerZip),
		Includes: []string{"rawdata/ground/grid/a.bytes"},
	}}
	err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(standaloneArchives)).
		Extract(context.Background(), standalonePath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrZipIntegrity)

	// Outer pack Size=0 rejected on Japan.
	outerZero := []resourceapi.Archive{{
		Name: "TablePatchPack_00.zip", Size: 0, CRC32: packCRC,
		Inner: []resourceapi.Archive{{
			Name: "GridA.zip", Size: int64(len(innerZip)), CRC32: crc32.ChecksumIEEE(innerZip),
			Includes: []string{"rawdata/ground/grid/a.bytes"},
		}},
	}}
	err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(outerZero)).
		Extract(context.Background(), packPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrZipIntegrity)

	// Inner bundle Size=0 rejected on Japan.
	innerZero := []resourceapi.Archive{{
		Name: "TablePatchPack_00.zip", Size: packSize, CRC32: packCRC,
		Inner: []resourceapi.Archive{{
			Name: "GridA.zip", Size: 0, CRC32: crc32.ChecksumIEEE(innerZip),
			Includes: []string{"rawdata/ground/grid/a.bytes"},
		}},
	}}
	err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(innerZero)).
		Extract(context.Background(), packPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrZipIntegrity)
}

func TestCatalogRawExtractRejectsKeyConflictAndOuterInnerCRC(t *testing.T) {
	t.Parallel()

	t.Run("WithCatalog and WithKey conflict", func(t *testing.T) {
		t.Parallel()
		client := extractor.New(
			resourceapi.ServerJapan,
			extractor.WithCatalog([]resourceapi.Archive{}),
			extractor.WithKey([]byte("secret")),
		)
		err := client.Extract(context.Background(), t.TempDir(), t.TempDir())
		require.ErrorIs(t, err, extractor.ErrConflictingCatalogAndKey)
	})

	t.Run("outer pack CRC mismatch fails", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		innerZip := buildEncryptedZipBytes(t, "GridA.zip", map[string][]byte{"grida.bytes": []byte("data")})
		packPath := filepath.Join(srcDir, "TablePatchPack_GroundGrid_00.zip")
		packSize, packCRC := buildPlainPackZip(t, packPath, map[string][]byte{"grida.zip": innerZip})

		archives := []resourceapi.Archive{{
			Name: "TablePatchPack_GroundGrid_00.zip", Size: packSize, CRC32: packCRC ^ 0x1,
			Inner: []resourceapi.Archive{{
				Name: "GridA.zip", Size: int64(len(innerZip)), CRC32: crc32.ChecksumIEEE(innerZip),
				Includes: []string{"rawdata/ground/grid/grida.bytes"},
			}},
		}}
		err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(archives)).
			Extract(context.Background(), packPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrZipIntegrity)
	})

	t.Run("inner zip catalog CRC mismatch fails without partial output", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		innerZip := buildEncryptedZipBytes(t, "GridA.zip", map[string][]byte{"grida.bytes": []byte("data")})
		packPath := filepath.Join(srcDir, "TablePatchPack_GroundGrid_00.zip")
		packSize, packCRC := buildPlainPackZip(t, packPath, map[string][]byte{"grida.zip": innerZip})

		archives := []resourceapi.Archive{{
			Name: "TablePatchPack_GroundGrid_00.zip", Size: packSize, CRC32: packCRC,
			Inner: []resourceapi.Archive{{
				Name: "GridA.zip", Size: int64(len(innerZip)), CRC32: crc32.ChecksumIEEE(innerZip) ^ 0xff,
				Includes: []string{"rawdata/ground/grid/grida.bytes"},
			}},
		}}
		err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(archives)).
			Extract(context.Background(), packPath, outDir)
		require.ErrorIs(t, err, extractor.ErrZipIntegrity)
		_, statErr := os.Stat(filepath.Join(outDir, "rawdata", "ground", "grid", "grida.bytes"))
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})
}

func TestCatalogRawExtractRejectsCorruptEntryPayload(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	outDir := t.TempDir()
	leafPath := filepath.Join(srcDir, "RootMotion.zip")
	payload := bytes.Repeat([]byte("motion-frame-"), 32)
	buildCustomZipFixture(t, leafPath, []rawZipEntrySpec{{
		name:             "aris.bytes",
		plain:            payload,
		method:           zip.Deflate,
		encrypted:        true,
		password:         fbsutils.CreateZipPassword("RootMotion.zip"),
		flipCipherOffset: 6,
	}})
	rawZip, err := os.ReadFile(leafPath)
	require.NoError(t, err)

	archives := []resourceapi.Archive{{
		Name: "RootMotion.zip", Size: int64(len(rawZip)), CRC32: crc32.ChecksumIEEE(rawZip),
		Includes: []string{"rawdata/rootmotion/aris.bytes"},
	}}
	err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(archives)).
		Extract(context.Background(), leafPath, outDir)
	require.ErrorIs(t, err, extractor.ErrZipIntegrity)

	_, statErr := os.Stat(filepath.Join(outDir, "rawdata", "rootmotion", "aris.bytes"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestCatalogRawExtractRejectsMissingExtraPackMembers(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	innerA := buildEncryptedZipBytes(t, "A.zip", map[string][]byte{"a.bytes": []byte("a")})
	innerB := buildEncryptedZipBytes(t, "B.zip", map[string][]byte{"b.bytes": []byte("b")})

	packMissingPath := filepath.Join(srcDir, "TablePatchPack_Missing.zip")
	sizeM, crcM := buildPlainPackZip(t, packMissingPath, map[string][]byte{"a.zip": innerA})
	missingArchives := []resourceapi.Archive{{
		Name: "TablePatchPack_Missing.zip", Size: sizeM, CRC32: crcM,
		Inner: []resourceapi.Archive{
			{
				Name: "A.zip", Size: int64(len(innerA)), CRC32: crc32.ChecksumIEEE(innerA),
				Includes: []string{"rawdata/ground/grid/a.bytes"},
			},
			{
				Name: "B.zip", Size: int64(len(innerB)), CRC32: crc32.ChecksumIEEE(innerB),
				Includes: []string{"rawdata/ground/grid/b.bytes"},
			},
		},
	}}
	err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(missingArchives)).
		Extract(context.Background(), packMissingPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)

	packExtraPath := filepath.Join(srcDir, "TablePatchPack_Extra.zip")
	sizeE, crcE := buildPlainPackZip(t, packExtraPath, map[string][]byte{"a.zip": innerA, "b.zip": innerB})
	extraArchives := []resourceapi.Archive{{
		Name: "TablePatchPack_Extra.zip", Size: sizeE, CRC32: crcE,
		Inner: []resourceapi.Archive{{
			Name: "A.zip", Size: int64(len(innerA)), CRC32: crc32.ChecksumIEEE(innerA),
			Includes: []string{"rawdata/ground/grid/a.bytes"},
		}},
	}}
	err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(extraArchives)).
		Extract(context.Background(), packExtraPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)
}

func TestCatalogRawExtractRejectsMissingExtraLeafAndMixedIncludes(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	leafOne := buildEncryptedZipBytes(t, "RootMotion.zip", map[string][]byte{"a.bytes": []byte("a")})
	leafOnePath := filepath.Join(srcDir, "RootMotion.zip")
	require.NoError(t, os.WriteFile(leafOnePath, leafOne, 0o600))

	missingEntry := []resourceapi.Archive{{
		Name: "RootMotion.zip", Size: int64(len(leafOne)), CRC32: crc32.ChecksumIEEE(leafOne),
		Includes: []string{"rawdata/rootmotion/a.bytes", "rawdata/rootmotion/b.bytes"},
	}}
	err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(missingEntry)).
		Extract(context.Background(), leafOnePath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)

	leafTwo := buildEncryptedZipBytes(t, "PropRootMotion.zip", map[string][]byte{
		"a.bytes": []byte("a"),
		"b.bytes": []byte("b"),
	})
	leafTwoPath := filepath.Join(srcDir, "PropRootMotion.zip")
	require.NoError(t, os.WriteFile(leafTwoPath, leafTwo, 0o600))

	extraEntry := []resourceapi.Archive{{
		Name: "PropRootMotion.zip", Size: int64(len(leafTwo)), CRC32: crc32.ChecksumIEEE(leafTwo),
		Includes: []string{"rawdata/proprootmotion/a.bytes"},
	}}
	err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(extraEntry)).
		Extract(context.Background(), leafTwoPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)

	mixed := []resourceapi.Archive{{
		Name:     "Mixed.zip",
		Includes: []string{"rawdata/ground/grid/a.bytes", "rawdata/ground/module/m.bytes"},
	}}
	err = extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(mixed)).
		Extract(context.Background(), t.TempDir(), t.TempDir())
	require.ErrorIs(t, err, extractor.ErrCatalogMismatch)
}

func TestCatalogRawExtractRejectsCollisionsAndAmbiguousDuplicates(t *testing.T) {
	t.Parallel()

	t.Run("case-insensitive destination collision fails before writing", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		zipA := buildEncryptedZipBytes(t, "A.zip", map[string][]byte{"Foo.bytes": []byte("A")})
		zipB := buildEncryptedZipBytes(t, "B.zip", map[string][]byte{"foo.bytes": []byte("B")})
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "A.zip"), zipA, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "B.zip"), zipB, 0o600))

		archives := []resourceapi.Archive{
			{Name: "A.zip", CRC32: crc32.ChecksumIEEE(zipA), Includes: []string{"rawdata/ground/grid/Foo.bytes"}},
			{Name: "B.zip", CRC32: crc32.ChecksumIEEE(zipB), Includes: []string{"rawdata/ground/grid/foo.bytes"}},
		}
		err := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives)).
			Extract(context.Background(), srcDir, outDir)
		require.ErrorIs(t, err, extractor.ErrDestinationCollision)

		entries, readErr := os.ReadDir(outDir)
		require.NoError(t, readErr)
		assert.Empty(t, entries)
	})

	t.Run("ambiguous duplicate input files in directory are rejected", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		dir1 := filepath.Join(srcDir, "Preload", "TableBundles")
		dir2 := filepath.Join(srcDir, "GameData", "TableBundles")
		require.NoError(t, os.MkdirAll(dir1, 0o755))
		require.NoError(t, os.MkdirAll(dir2, 0o755))

		zipBytes := buildEncryptedZipBytes(t, "hod.zip", map[string][]byte{"hod.bytes": []byte("h")})
		require.NoError(t, os.WriteFile(filepath.Join(dir1, "hod.zip"), zipBytes, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir2, "hod.zip"), zipBytes, 0o600))

		archives := []resourceapi.Archive{
			{Name: "hod.zip", CRC32: crc32.ChecksumIEEE(zipBytes), Includes: []string{"rawdata/ground/grid/hod.bytes"}},
		}
		err := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives)).
			Extract(context.Background(), srcDir, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrCatalogMismatch)
	})
}

func TestCatalogRawExtractRejectsUnsafePathsAndSymlinkEscape(t *testing.T) {
	t.Parallel()

	t.Run("nested subdir include and multi-component zip entry are rejected", func(t *testing.T) {
		t.Parallel()
		nestedCatalog := []resourceapi.Archive{{
			Name:     "Bad.zip",
			Includes: []string{"rawdata/ground/grid/sub/foo.bytes"},
		}}
		err := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(nestedCatalog)).
			Extract(context.Background(), t.TempDir(), t.TempDir())
		require.ErrorIs(t, err, extractor.ErrUnsafePath)

		srcDir := t.TempDir()
		badLeaf := buildEncryptedZipBytes(t, "BadLeaf.zip", map[string][]byte{"sub/foo.bytes": []byte("x")})
		leafPath := filepath.Join(srcDir, "BadLeaf.zip")
		require.NoError(t, os.WriteFile(leafPath, badLeaf, 0o600))

		archives := []resourceapi.Archive{{
			Name: "BadLeaf.zip", CRC32: crc32.ChecksumIEEE(badLeaf),
			Includes: []string{"rawdata/ground/grid/foo.bytes"},
		}}
		err = extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives)).
			Extract(context.Background(), leafPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrUnsafePath)
	})

	t.Run("symlink escape inside output directory is blocked by os.Root", func(t *testing.T) {
		t.Parallel()
		baseDir := t.TempDir()
		outsideDir := filepath.Join(baseDir, "outside")
		outDir := filepath.Join(baseDir, "out")
		require.NoError(t, os.MkdirAll(outsideDir, 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(outDir, "rawdata", "ground"), 0o755))
		require.NoError(t, os.Symlink(outsideDir, filepath.Join(outDir, "rawdata", "ground", "grid")))

		srcDir := t.TempDir()
		zipBytes := buildEncryptedZipBytes(t, "hod.zip", map[string][]byte{"hod.bytes": []byte("secret")})
		zipPath := filepath.Join(srcDir, "hod.zip")
		require.NoError(t, os.WriteFile(zipPath, zipBytes, 0o600))

		archives := []resourceapi.Archive{{
			Name: "hod.zip", CRC32: crc32.ChecksumIEEE(zipBytes),
			Includes: []string{"rawdata/ground/grid/hod.bytes"},
		}}
		err := extractor.New(resourceapi.ServerGlobal, extractor.WithCatalog(archives)).
			Extract(context.Background(), zipPath, outDir)
		require.Error(t, err)

		entries, readErr := os.ReadDir(outsideDir)
		require.NoError(t, readErr)
		assert.Empty(t, entries, "symlink escape must not write outside output root")
	})
}

func buildPlainPackWithMethod(t *testing.T, method uint16, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:   name,
		Method: method,
	})
	require.NoError(t, err)
	_, err = w.Write(body)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestCatalogRawExtractPlainPackDataDescriptorValidation(t *testing.T) {
	t.Parallel()

	payload := []byte{19, 2, 1, 255, 0, 46, 71}
	innerZip := buildEncryptedZipBytes(t, "GridDD.zip", map[string][]byte{"a.bytes": payload})

	methods := []struct {
		name   string
		method uint16
	}{
		{name: "store", method: zip.Store},
		{name: "deflate", method: zip.Deflate},
	}

	for _, tc := range methods {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			packBytes := buildPlainPackWithMethod(t, tc.method, "griddd.zip", innerZip)

			// Verify archive/zip emitted a data descriptor (bit 3) right before the outer central directory.
			ddSig := []byte{'P', 'K', 0x07, 0x08}
			cdPos := bytes.LastIndex(packBytes, []byte{'P', 'K', 0x01, 0x02})
			require.GreaterOrEqual(t, cdPos, 16)
			ddPos := cdPos - 16
			require.Equal(t, ddSig, packBytes[ddPos:ddPos+4])

			// Valid data descriptor control extracts intact bytes.
			goodPath := filepath.Join(t.TempDir(), "TablePatchPack_DD.zip")
			require.NoError(t, os.WriteFile(goodPath, packBytes, 0o600))
			goodOut := t.TempDir()
			goodArchives := []resourceapi.Archive{{
				Name: "TablePatchPack_DD.zip", Size: int64(len(packBytes)), CRC32: crc32.ChecksumIEEE(packBytes),
				Inner: []resourceapi.Archive{
					makeLeafArchive("GridDD.zip", innerZip, "rawdata/ground/grid/a.bytes"),
				},
			}}
			err := extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(goodArchives)).
				Extract(context.Background(), goodPath, goodOut)
			require.NoError(t, err)
			got, readErr := os.ReadFile(filepath.Join(goodOut, "rawdata", "ground", "grid", "a.bytes"))
			require.NoError(t, readErr)
			assert.Equal(t, payload, got)

			// Corrupt the data descriptor CRC32 while updating outer pack CRC32 to isolate DD verification.
			corruptBytes := bytes.Clone(packBytes)
			corruptBytes[ddPos+4] ^= 0x01
			badPath := filepath.Join(t.TempDir(), "TablePatchPack_DD.zip")
			require.NoError(t, os.WriteFile(badPath, corruptBytes, 0o600))
			badOut := t.TempDir()
			badArchives := []resourceapi.Archive{{
				Name: "TablePatchPack_DD.zip", Size: int64(len(corruptBytes)), CRC32: crc32.ChecksumIEEE(corruptBytes),
				Inner: []resourceapi.Archive{
					makeLeafArchive("GridDD.zip", innerZip, "rawdata/ground/grid/a.bytes"),
				},
			}}
			err = extractor.New(resourceapi.ServerJapan, extractor.WithCatalog(badArchives)).
				Extract(context.Background(), badPath, badOut)
			require.ErrorIs(t, err, extractor.ErrZipIntegrity)
			_, statErr := os.Stat(filepath.Join(badOut, "rawdata", "ground", "grid", "a.bytes"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}
