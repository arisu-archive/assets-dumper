package cli_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/cli"
	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/extractor"

	_ "github.com/mutecomm/go-sqlcipher/v4"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	memorypack "github.com/arisu-archive/memorypack-go/v2"
	planabattle "github.com/arisu-archive/plana-dao/battle"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

type cliLogicDoc struct {
	DataList []cliLogicRow `json:"data_list"`
}

type cliLogicRow struct {
	GroupID string         `json:"GroupId"`
	Level   int32          `json:"Level"`
	Data    map[string]any `json:"Data"`
}

func testRandomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func strPtr(s string) *string {
	return &s
}

func cliTestSQLiteDSN(t *testing.T, dbPath string, key []byte) string {
	t.Helper()
	absPath, err := filepath.Abs(dbPath)
	require.NoError(t, err)

	q := url.Values{}
	if len(key) > 0 {
		q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
		q.Set("_pragma_cipher_page_size", "4096")
	}
	uriPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath, RawQuery: q.Encode()}).String()
}

func buildLogicEffectFixtureDB(t *testing.T, dbPath string, key []byte) {
	t.Helper()
	var dao planabattle.LogicEffectDAO = &planabattle.AccumulateDamageFromTargetsEffectDAO{
		LogicEffectDAOBase: planabattle.LogicEffectDAOBase{
			Level:      1,
			GroupId:    strPtr("CLI_Test_Effect"),
			Category:   planaflatdata.LogicEffectCategoryBuff,
			TemplateId: strPtr("AccumulateDamageFromTargets"),
		},
		LimitSourceStat: planaflatdata.StatTypeAttackPower,
		LimitAmount:     42,
	}
	blob, err := memorypack.Serialize(&dao)
	require.NoError(t, err)

	db, err := sql.Open("sqlite3", cliTestSQLiteDSN(t, dbPath, key))
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close())
	}()

	_, err = db.Exec(`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, "CLI_Test_Effect", 1, blob)
	require.NoError(t, err)
}

func assertNoKeyMaterial(t *testing.T, output string, keys ...[]byte) {
	t.Helper()
	for _, key := range keys {
		if len(key) == 0 {
			continue
		}
		assert.NotContains(t, output, string(key))
		assert.NotContains(t, output, hex.EncodeToString(key))
		assert.NotContains(t, output, strings.ToUpper(hex.EncodeToString(key)))
		assert.NotContains(t, output, base64.StdEncoding.EncodeToString(key))
	}
	assert.NotContains(t, output, "_pragma_key")
	assert.NotContains(t, output, "_pragma_cipher_page_size")
}

func setTestTempDir(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	t.Setenv("TMP", tmpDir)
	t.Setenv("TEMP", tmpDir)

	wantInfo, err := os.Stat(tmpDir)
	require.NoError(t, err)
	gotInfo, err := os.Stat(os.TempDir())
	require.NoError(t, err)
	require.True(t, os.SameFile(wantInfo, gotInfo), "os.TempDir() = %q, want %q", os.TempDir(), tmpDir)
	return tmpDir
}

func TestExtractCommandHappyPaths(t *testing.T) {
	_ = setTestTempDir(t)

	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	t.Run("extracts battle DB via --key-stdin", func(t *testing.T) {
		outDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		cmd := cli.NewRootCommand(cli.Config{
			In:  strings.NewReader(keyB64 + "\n"),
			Out: &stdout,
			Err: &stderr,
		})
		cmd.SetArgs([]string{"extract", "-s", "japan", "-i", dbPath, "-o", outDir, "--key-stdin"})

		require.NoError(t, cmd.ExecuteContext(context.Background()))
		assertNoKeyMaterial(t, stdout.String()+stderr.String(), key)
		assert.Empty(t, stdout.String())

		data, err := os.ReadFile(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_PC.json"))
		require.NoError(t, err)
		var doc cliLogicDoc
		require.NoError(t, json.Unmarshal(data, &doc))
		require.Len(t, doc.DataList, 1)
		assert.Equal(t, "CLI_Test_Effect", doc.DataList[0].GroupID)
		assert.InDelta(t, float64(42), doc.DataList[0].Data["LimitAmount"], 0)
	})

	t.Run("extracts battle DB via backward-compatible -k flag", func(t *testing.T) {
		outDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		cmd := cli.NewRootCommand(cli.Config{
			Out: &stdout,
			Err: &stderr,
		})
		cmd.SetArgs([]string{"x", "-s", "japan", "-i", dbPath, "-o", outDir, "-k", keyB64})

		require.NoError(t, cmd.ExecuteContext(context.Background()))
		assertNoKeyMaterial(t, stdout.String()+stderr.String(), key)
		assert.Empty(t, stdout.String())

		_, err := os.Stat(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_PC.json"))
		require.NoError(t, err)
	})
}

func TestExtractCommandRejectsConflictingAndInvalidKeys(t *testing.T) {
	t.Parallel()

	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	t.Run("rejects -k and --key-stdin together", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"extract", "-s", "japan", "-i", dbPath, "-o", t.TempDir(), "-k", keyB64, "--key-stdin"},
			{"extract", "-s", "japan", "-i", dbPath, "-o", t.TempDir(), "-k", "", "--key-stdin"},
		} {
			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand(cli.Config{
				In:  strings.NewReader(keyB64 + "\n"),
				Out: &stdout,
				Err: &stderr,
			})
			cmd.SetArgs(args)

			err := cmd.ExecuteContext(context.Background())
			require.ErrorIs(t, err, cli.ErrConflictingKeyFlags)
			assertNoKeyMaterial(t, err.Error()+stdout.String()+stderr.String(), key)
		}
	})

	t.Run("rejects invalid --key-stdin payloads without leaking input", func(t *testing.T) {
		t.Parallel()
		secretGarbage := "not-valid-base64-secret-token!!!"
		cases := []struct {
			name  string
			stdin string
		}{
			{name: "empty", stdin: ""},
			{name: "newline_only", stdin: "\n"},
			{name: "invalid_base64", stdin: secretGarbage + "\n"},
			{name: "multiline", stdin: keyB64 + "\n" + keyB64 + "\n"},
			{name: "oversized", stdin: strings.Repeat("A", 5000) + "\n"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var stdout, stderr bytes.Buffer
				cmd := cli.NewRootCommand(cli.Config{
					In:  strings.NewReader(tc.stdin),
					Out: &stdout,
					Err: &stderr,
				})
				cmd.SetArgs([]string{"extract", "-s", "japan", "-i", dbPath, "-o", t.TempDir(), "--key-stdin"})

				err := cmd.ExecuteContext(context.Background())
				require.ErrorIs(t, err, cli.ErrInvalidKey)
				combined := err.Error() + stdout.String() + stderr.String()
				assertNoKeyMaterial(t, combined, key)
				assert.NotContains(t, combined, secretGarbage)
			})
		}
	})
}

func TestExtractRootCommandWrapperNoSecretOrSpoolLeak(t *testing.T) {
	spoolTmp := setTestTempDir(t)

	key := testRandomKey(t)
	wrongKey := testRandomKey(t)
	wrongKeyB64 := base64.StdEncoding.EncodeToString(wrongKey)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	var stdout, stderr bytes.Buffer
	exitCode := cli.Execute(cli.Config{
		Version: "test",
		In:      strings.NewReader(wrongKeyB64 + "\n"),
		Out:     &stdout,
		Err:     &stderr,
		Args:    []string{"-v", "x", "-s", "japan", "-i", dbPath, "-o", t.TempDir(), "--key-stdin"},
	})

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "verbose mode enabled")
	assertNoKeyMaterial(t, stdout.String()+stderr.String(), key, wrongKey)

	entries, err := os.ReadDir(spoolTmp)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), "assets-dumper-battle-"))
	}
}

type cliCryptoKeys [3]uint32

func newCLICryptoKeys(password []byte) cliCryptoKeys {
	k := cliCryptoKeys{archive.Keys0, archive.Keys1, archive.Keys2}
	for _, b := range password {
		k.update(b)
	}
	return k
}

func (k *cliCryptoKeys) update(p byte) {
	k[0] = crc32.IEEETable[(k[0]^uint32(p))&0xff] ^ (k[0] >> 8)
	k[1] += k[0] & 0xff
	k[1] = k[1]*134775813 + 1
	k[2] = crc32.IEEETable[(k[2]^uint32(byte(k[1]>>24)))&0xff] ^ (k[2] >> 8)
}

func (k *cliCryptoKeys) encryptByte(p byte) byte {
	t := k[2] | 2
	stream := byte(((t * (t ^ 1)) >> 8) & 0xff)
	k.update(p)
	return p ^ stream
}

func buildCLIEncryptedZip(t *testing.T, passwordName string, entries map[string][]byte, flipCipherOffset int) []byte {
	t.Helper()
	password := fbsutils.CreateZipPassword(passwordName)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, plain := range entries {
		var compressed bytes.Buffer
		fw, err := flate.NewWriter(&compressed, flate.DefaultCompression)
		require.NoError(t, err)
		_, err = fw.Write(plain)
		require.NoError(t, err)
		require.NoError(t, fw.Close())

		crc := crc32.ChecksumIEEE(plain)
		keys := newCLICryptoKeys(password)
		payload := compressed.Bytes()
		rawBody := make([]byte, 0, 12+len(payload))
		header := [12]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, byte(crc >> 24)}
		for _, b := range header {
			rawBody = append(rawBody, keys.encryptByte(b))
		}
		for _, b := range payload {
			rawBody = append(rawBody, keys.encryptByte(b))
		}
		if flipCipherOffset >= 0 {
			idx := 12 + flipCipherOffset
			require.Less(t, idx, len(rawBody))
			rawBody[idx] ^= 0x01
		}

		fh := &zip.FileHeader{
			Name:               name,
			Method:             zip.Deflate,
			Flags:              archive.FlagIsEncrypted,
			CRC32:              crc,
			CompressedSize64:   uint64(len(rawBody)),
			UncompressedSize64: uint64(len(plain)),
		}
		w, err := zw.CreateRaw(fh)
		require.NoError(t, err)
		_, err = w.Write(rawBody)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

type cliPackInfo struct {
	size int64
	crc  int64
}

func buildCLIPlainPack(t *testing.T, packPath string, innerFiles map[string][]byte) cliPackInfo {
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
	return cliPackInfo{size: int64(len(data)), crc: int64(crc32.ChecksumIEEE(data))}
}

func makeJapanBundle(path string, data []byte, includes ...string) provider.JapanTableBundle {
	return provider.JapanTableBundle{
		Path:     path,
		Bytes:    int64(len(data)),
		Crc:      int64(crc32.ChecksumIEEE(data)),
		Includes: includes,
	}
}

func writeStandaloneJapanBundle(
	t *testing.T,
	zipPath string,
	entries map[string][]byte,
	includes ...string,
) provider.JapanTableBundle {
	t.Helper()
	zipName := filepath.Base(zipPath)
	data := buildCLIEncryptedZip(t, zipName, entries, -1)
	require.NoError(t, os.WriteFile(zipPath, data, 0o600))
	return makeJapanBundle(zipName, data, includes...)
}

type japanFixture struct {
	catalogPath string
	packPath    string
	expected    map[string][]byte
}

func buildJapanCatalogFixture(t *testing.T, srcDir string) japanFixture {
	t.Helper()

	expected := map[string][]byte{
		"rawdata/ground/grid/rb_01_en0015_p01_d.bytes":     {0x10, 0x20, 0x30, 0x40, 0x50},
		"rawdata/ground/nodelayer/stage01_nodelayer.bytes": {0xaa, 0xbb, 0xcc, 0xdd},
		"rawdata/ground/stage/bytes/stage01.bytes":         {0x01, 0x02, 0x03, 0x04, 0x05, 0x06},
		"rawdata/ground/stage/bytes/260317.wlt":            []byte("%YAML 1.1\n--- !u!1 &1\nLightingDataAsset:\n"),
		"rawdata/rootmotion/aris_original.bytes":           []byte("flatbuffer-rootmotion-raw"),
		"rawdata/proprootmotion/prop_01.bytes":             []byte("flatbuffer-proprootmotion-raw"),
	}

	innerGrid := buildCLIEncryptedZip(t, "rb_01_EN0015_p01_d.zip", map[string][]byte{
		"rb_01_en0015_p01_d.bytes": expected["rawdata/ground/grid/rb_01_en0015_p01_d.bytes"],
	}, -1)
	innerNode := buildCLIEncryptedZip(t, "Stage01_NodeLayer.zip", map[string][]byte{
		"stage01_nodelayer.bytes": expected["rawdata/ground/nodelayer/stage01_nodelayer.bytes"],
	}, -1)
	innerStage := buildCLIEncryptedZip(t, "Stage01.zip", map[string][]byte{
		"stage01.bytes": expected["rawdata/ground/stage/bytes/stage01.bytes"],
		"260317.wlt":    expected["rawdata/ground/stage/bytes/260317.wlt"],
	}, -1)
	packPath := filepath.Join(srcDir, "TablePatchPack_GroundGrid_00.zip")
	pack := buildCLIPlainPack(t, packPath, map[string][]byte{
		"rb_01_en0015_p01_d.zip": innerGrid,
		"stage01_nodelayer.zip":  innerNode,
		"stage01.zip":            innerStage,
	})

	gridBundle := makeJapanBundle(
		"rb_01_EN0015_p01_d.zip", innerGrid, "rawdata/ground/grid/rb_01_en0015_p01_d.bytes",
	)
	nodeBundle := makeJapanBundle(
		"Stage01_NodeLayer.zip", innerNode, "rawdata/ground/nodelayer/stage01_nodelayer.bytes",
	)
	stageBundle := makeJapanBundle(
		"Stage01.zip", innerStage,
		"rawdata/ground/stage/bytes/stage01.bytes",
		"rawdata/ground/stage/bytes/260317.wlt",
	)
	tc := provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"rb_01_en0015_p01_d.zip": gridBundle,
			"rootmotion.zip": writeStandaloneJapanBundle(
				t, filepath.Join(srcDir, "RootMotion.zip"),
				map[string][]byte{"aris_original.bytes": expected["rawdata/rootmotion/aris_original.bytes"]},
				"rawdata/rootmotion/aris_original.bytes",
			),
			"proprootmotion.zip": writeStandaloneJapanBundle(
				t, filepath.Join(srcDir, "PropRootMotion.zip"),
				map[string][]byte{"prop_01.bytes": expected["rawdata/proprootmotion/prop_01.bytes"]},
				"rawdata/proprootmotion/prop_01.bytes",
			),
			"module.zip": writeStandaloneJapanBundle(
				t, filepath.Join(srcDir, "Module.zip"),
				map[string][]byte{"mod_01.bytes": []byte("legacy-module")},
				"rawdata/ground/module/mod_01.bytes",
			),
		},
		TablePatchPack: map[string]provider.JapanTablePatchPack{
			"TablePatchPack_GroundGrid_00.zip": {
				Name:        "TablePatchPack_GroundGrid_00.zip",
				Size:        pack.size,
				Crc:         pack.crc,
				BundleFiles: []provider.JapanTableBundle{gridBundle, nodeBundle, stageBundle},
			},
		},
	}

	catalogBytes, err := memorypack.Serialize(&tc)
	require.NoError(t, err)
	catalogPath := filepath.Join(srcDir, "TableCatalog.bytes")
	require.NoError(t, os.WriteFile(catalogPath, catalogBytes, 0o600))
	return japanFixture{catalogPath: catalogPath, packPath: packPath, expected: expected}
}

func TestExtractCommandCatalogJapanEndToEnd(t *testing.T) {
	spoolTmp := setTestTempDir(t)

	srcDir := t.TempDir()
	outDir := t.TempDir()
	fix := buildJapanCatalogFixture(t, srcDir)

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
	})
	cmd.SetArgs([]string{"extract", "-s", "japan", "-i", srcDir, "-o", outDir, "--catalog", fix.catalogPath})

	require.NoError(t, cmd.ExecuteContext(context.Background()))

	for rel, want := range fix.expected {
		got, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel)))
		require.NoError(t, err, "missing rawdata file %s", rel)
		assert.Equal(t, want, got, "rawdata mismatch for %s", rel)
	}

	_, modErr := os.Stat(filepath.Join(outDir, "rawdata", "ground", "module"))
	require.ErrorIs(t, modErr, os.ErrNotExist)

	entries, err := os.ReadDir(spoolTmp)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), "assets-dumper-raw-inner-"))
	}
}

type globalFixture struct {
	catalogPath  string
	hodStagePath string
	gridData     []byte
	stageData    []byte
	wltData      []byte
}

func buildGlobalCatalogFixture(t *testing.T, srcDir string) globalFixture {
	t.Helper()
	preloadDir := filepath.Join(srcDir, "Preload", "TableBundles")
	gameDataDir := filepath.Join(srcDir, "GameData", "TableBundles")
	catalogDir := filepath.Join(srcDir, "Catalog", "TableBundles")
	require.NoError(t, os.MkdirAll(preloadDir, 0o755))
	require.NoError(t, os.MkdirAll(gameDataDir, 0o755))
	require.NoError(t, os.MkdirAll(catalogDir, 0o755))

	gridData := []byte("global-hod-grid-bytes")
	stageData := []byte("global-hod-stage-bytes")
	wltData := []byte("%YAML 1.1\nLighting:\n")

	hodGridZip := buildCLIEncryptedZip(t, "hod_grid.zip", map[string][]byte{"hod.bytes": gridData}, -1)
	hodStageZip := buildCLIEncryptedZip(t, "hod.zip", map[string][]byte{
		"hod.bytes":  stageData,
		"260317.wlt": wltData,
	}, -1)
	hodStagePath := filepath.Join(gameDataDir, "hod.zip")
	require.NoError(t, os.WriteFile(filepath.Join(preloadDir, "hod_grid.zip"), hodGridZip, 0o600))
	require.NoError(t, os.WriteFile(hodStagePath, hodStageZip, 0o600))

	tc := provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"hod_grid.zip": {
				Path:     "hod_grid.zip",
				Crc:      int64(crc32.ChecksumIEEE(hodGridZip)),
				Includes: []string{"rawdata/ground/grid/hod.bytes"},
			},
			"hod.zip": {
				Path: "hod.zip",
				Crc:  0,
				Includes: []string{
					"rawdata/ground/stage/bytes/hod.bytes",
					"rawdata/ground/stage/bytes/260317.wlt",
				},
			},
		},
	}
	catalogBytes, err := memorypack.Serialize(&tc)
	require.NoError(t, err)
	catalogPath := filepath.Join(catalogDir, "TableCatalog.bytes")
	require.NoError(t, os.WriteFile(catalogPath, catalogBytes, 0o600))
	return globalFixture{
		catalogPath:  catalogPath,
		hodStagePath: hodStagePath,
		gridData:     gridData,
		stageData:    stageData,
		wltData:      wltData,
	}
}

func TestExtractCommandCatalogGlobalDirectoryAndSingleFile(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	fix := buildGlobalCatalogFixture(t, srcDir)

	t.Run("extracts directory through ExecuteContext wrapper", func(t *testing.T) {
		t.Parallel()
		outDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		exitCode := cli.ExecuteContext(context.Background(), cli.Config{
			Version: "test",
			In:      strings.NewReader(""),
			Out:     &stdout,
			Err:     &stderr,
			Args:    []string{"x", "-s", "global", "-i", srcDir, "-o", outDir, "--catalog", fix.catalogPath},
		})
		require.Equal(t, 0, exitCode, "stderr: %s", stderr.String())

		gotGrid, readErr := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "grid", "hod.bytes"))
		require.NoError(t, readErr)
		assert.Equal(t, fix.gridData, gotGrid)

		gotStage, readErr := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "hod.bytes"))
		require.NoError(t, readErr)
		assert.Equal(t, fix.stageData, gotStage)

		gotWlt, readErr := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "260317.wlt"))
		require.NoError(t, readErr)
		assert.Equal(t, fix.wltData, gotWlt)
	})

	t.Run("extracts single GameData file with --catalog", func(t *testing.T) {
		t.Parallel()
		outDir := t.TempDir()
		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{
			"extract", "-s", "global", "-i", fix.hodStagePath, "-o", outDir, "--catalog", fix.catalogPath,
		})

		require.NoError(t, cmd.ExecuteContext(context.Background()))

		gotStage, readErr := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "hod.bytes"))
		require.NoError(t, readErr)
		assert.Equal(t, fix.stageData, gotStage)

		gotWlt, readErr := os.ReadFile(filepath.Join(outDir, "rawdata", "ground", "stage", "bytes", "260317.wlt"))
		require.NoError(t, readErr)
		assert.Equal(t, fix.wltData, gotWlt)

		_, gridErr := os.Stat(filepath.Join(outDir, "rawdata", "ground", "grid"))
		require.ErrorIs(t, gridErr, os.ErrNotExist)
	})
}

func TestExtractCommandCatalogConflicts(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	fix := buildJapanCatalogFixture(t, srcDir)
	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)

	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{
			name: "catalog_and_key",
			args: []string{
				"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(), "--catalog", fix.catalogPath, "-k", keyB64,
			},
		},
		{
			name: "catalog_and_empty_key",
			args: []string{
				"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(), "--catalog", fix.catalogPath, "-k", "",
			},
		},
		{
			name: "catalog_and_key_stdin",
			args: []string{
				"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(), "--catalog", fix.catalogPath, "--key-stdin",
			},
			stdin: keyB64 + "\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			cmd := cli.NewRootCommand(cli.Config{
				In:  strings.NewReader(tc.stdin),
				Out: &stdout,
				Err: &stderr,
			})
			cmd.SetArgs(tc.args)

			err := cmd.ExecuteContext(context.Background())
			require.ErrorIs(t, err, cli.ErrConflictingCatalogFlags)
			assertNoKeyMaterial(t, err.Error()+stdout.String()+stderr.String(), key)
		})
	}
}

func TestExtractCommandCatalogInvalidInputs(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	fix := buildJapanCatalogFixture(t, srcDir)

	t.Run("rejects empty --catalog path", func(t *testing.T) {
		t.Parallel()
		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(), "--catalog", ""})

		err := cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, cli.ErrInvalidCatalogPath)
	})

	t.Run("rejects missing --catalog file", func(t *testing.T) {
		t.Parallel()
		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{
			"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(),
			"--catalog", filepath.Join(t.TempDir(), "missing.bytes"),
		})

		err := cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("rejects truncated --catalog file", func(t *testing.T) {
		t.Parallel()
		badCatalog := filepath.Join(t.TempDir(), "bad.bytes")
		require.NoError(t, os.WriteFile(badCatalog, []byte{0x02, 0x01}, 0o600))

		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{"extract", "-s", "japan", "-i", srcDir, "-o", t.TempDir(), "--catalog", badCatalog})

		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parse table catalog")
	})

	t.Run("rejects mismatched server catalog", func(t *testing.T) {
		t.Parallel()
		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{"extract", "-s", "global", "-i", srcDir, "-o", t.TempDir(), "--catalog", fix.catalogPath})

		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parse table catalog")
	})
}

func TestExtractCommandNestedPatchPackWithoutCatalogAndCorruptRawZip(t *testing.T) {
	t.Parallel()

	t.Run("single nested TablePatchPack without --catalog fails cleanly", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()
		fix := buildJapanCatalogFixture(t, srcDir)

		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{"extract", "-s", "japan", "-i", fix.packPath, "-o", outDir})

		err := cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, extractor.ErrNestedPatchPack)

		entries, readErr := os.ReadDir(outDir)
		require.NoError(t, readErr)
		assert.Empty(t, entries)
	})

	t.Run("corrupt rawdata ZIP fails integrity check without partial outputs", func(t *testing.T) {
		t.Parallel()
		srcDir := t.TempDir()
		outDir := t.TempDir()

		corruptZip := buildCLIEncryptedZip(t, "hod.zip", map[string][]byte{
			"hod.bytes": bytes.Repeat([]byte("corrupt-payload-"), 8),
		}, 4)
		zipPath := filepath.Join(srcDir, "hod.zip")
		require.NoError(t, os.WriteFile(zipPath, corruptZip, 0o600))

		tc := provider.GlobalTableCatalog{
			TableBundles: map[string]provider.GlobalTableBundle{
				"hod.zip": {
					Path:     "hod.zip",
					Crc:      int64(crc32.ChecksumIEEE(corruptZip)),
					Includes: []string{"rawdata/ground/grid/hod.bytes"},
				},
			},
		}
		catalogBytes, err := memorypack.Serialize(&tc)
		require.NoError(t, err)
		catalogPath := filepath.Join(srcDir, "TableCatalog.bytes")
		require.NoError(t, os.WriteFile(catalogPath, catalogBytes, 0o600))

		cmd := cli.NewRootCommand(cli.Config{})
		cmd.SetArgs([]string{"extract", "-s", "global", "-i", zipPath, "-o", outDir, "--catalog", catalogPath})

		err = cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, extractor.ErrZipIntegrity)

		_, outErr := os.Stat(filepath.Join(outDir, "rawdata", "ground", "grid", "hod.bytes"))
		require.ErrorIs(t, outErr, os.ErrNotExist)
		gridEntries, readErr := os.ReadDir(filepath.Join(outDir, "rawdata", "ground", "grid"))
		if readErr == nil {
			assert.Empty(t, gridEntries)
		}
	})
}

func TestExtractCommandKeyStdinRespectsContextCancel(t *testing.T) {
	t.Parallel()

	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = pw.Close()
		_ = pr.Close()
	})

	secretPrefix := base64.StdEncoding.EncodeToString(testRandomKey(t))
	_, err = pw.WriteString(secretPrefix)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		In:  pr,
		Out: &stdout,
		Err: &stderr,
	})
	cmd.SetArgs([]string{
		"extract", "-s", "japan", "-i", filepath.Join(t.TempDir(), "missing.db"),
		"-o", t.TempDir(), "--key-stdin",
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- cmd.ExecuteContext(ctx)
	}()

	time.AfterFunc(30*time.Millisecond, cancel)

	select {
	case execErr := <-errCh:
		require.ErrorIs(t, execErr, context.Canceled)
		combined := execErr.Error() + stdout.String() + stderr.String()
		assert.NotContains(t, combined, secretPrefix)
		assert.Empty(t, stdout.String())
	case <-time.After(2 * time.Second):
		t.Fatal("extract --key-stdin remained blocked after context cancellation")
	}
}
