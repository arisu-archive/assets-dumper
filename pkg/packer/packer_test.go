package packer_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/packer"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	_ "github.com/mutecomm/go-sqlcipher/v4"

	aronaexcel "github.com/arisu-archive/arona-flatbuffers/go/excel"
	aronaflatdata "github.com/arisu-archive/arona-flatbuffers/go/flatdata"
	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

type zipEntrySpec struct {
	name   string
	method uint16
	plain  []byte
}

type sqlInsert struct {
	q    string
	args []any
}

type encryptedDBSpec struct {
	path    string
	key     []byte
	ddl     []string
	inserts []sqlInsert
}

func buildEncryptedTableZip(t *testing.T, zipPath string, entries []zipEntrySpec) {
	t.Helper()
	password := fbsutils.CreateZipPassword(filepath.Base(zipPath))

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
			Name:   e.name,
			Method: e.method,
		}, e.plain, password))
	}
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0o600))
}

func readAllRawZipEntries(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, zr.Close())
	}()

	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		r, openErr := f.OpenRaw()
		require.NoError(t, openErr)
		raw, readErr := io.ReadAll(r)
		require.NoError(t, readErr)
		out[f.Name] = raw
	}
	return out
}

func encodeJapanFlatData(t *testing.T, dto fbsutils.FlatData) []byte {
	t.Helper()
	wire, err := dto.Marshal()
	require.NoError(t, err)
	return table.EncryptFlatDataBytes(dto, wire)
}

func buildNegativeFloatConstCommon(t *testing.T) []byte {
	t.Helper()
	rawTable := &planaflatdata.ConstCommonExcelTableDto{
		DataList: []planaflatdata.ConstCommonExcelDto{
			{AccountMaxLevel: 90, CafeCameraDragThreshold: -135000000},
		},
	}
	rawTable.InitKey([]byte{})
	origWire, err := rawTable.Marshal()
	require.NoError(t, err)
	return table.EncryptFlatDataBytes(rawTable, origWire)
}

func buildMixedExcelZipFixture(t *testing.T, zipPath string) {
	t.Helper()
	emojiBytes := encodeJapanFlatData(t, &planaflatdata.CharacterDialogEmojiExcelTableDto{
		DataList: []planaflatdata.CharacterDialogEmojiExcelDto{
			{
				GroupID: 1001, TargetIndex: 3, DialogType: "Talk", Duration: 2500,
				HideUI: true, LocalizeKr: "emoji_kr", LocalizeJp: "emoji_jp",
			},
		},
	})
	gachaBytes := encodeJapanFlatData(t, &planaflatdata.GachaSelectPickupGroupExcelTableDto{
		DataList: []planaflatdata.GachaSelectPickupGroupExcelDto{
			{ID: 2001, NameKr: "pickup_orig", GachaGroupID: 3001, CharacterID: 4001},
		},
	})

	buildEncryptedTableZip(t, zipPath, []zipEntrySpec{
		{name: "characterdialogemojiexceltable.bytes", method: zip.Deflate, plain: emojiBytes},
		{name: "gachaselectpickupgroupexceltable.bytes", method: zip.Store, plain: gachaBytes},
		{name: "constcommonexceltable.bytes", method: zip.Deflate, plain: buildNegativeFloatConstCommon(t)},
		{name: "minigamecardexceltable.bytes", method: zip.Deflate, plain: buildMissingSlotMinigameCard(t)},
		{name: "animatordatatable.bytes", method: zip.Deflate, plain: buildRawStringAnimatorData(t)},
		{name: "localizeetcexceltable.bytes", method: zip.Deflate, plain: []byte{0xca, 0xfe, 0xba, 0xbe, 1, 2, 3, 4}},
		{name: "rawcipher.json", method: zip.Deflate, plain: []byte{0xde, 0xad, 0xbe, 0xef, 0x99, 0x88}},
	})
}

func assertNoLeftoverTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), ".atomic-"), "leftover temp file %s", e.Name())
	}
}

func mutateFirstRowField(t *testing.T, rawJSON []byte, field string, newVal any) []byte {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rawJSON, &doc))
	list, ok := doc["data_list"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, list)
	row0, ok := list[0].(map[string]any)
	require.True(t, ok)
	row0[field] = newVal
	out, err := json.MarshalIndent(doc, "", "  ")
	require.NoError(t, err)
	return out
}

func TestPackZipZeroModificationPreservesExactBytes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)
	baseBytes, err := os.ReadFile(baseZip)
	require.NoError(t, err)

	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))

	noChangeDir := t.TempDir()
	noChangeZip := filepath.Join(noChangeDir, "Excel.zip")
	res, err := packer.Pack(ctx, packer.Request{
		Server:     resourceapi.ServerJapan,
		BasePath:   baseZip,
		InputPath:  filepath.Join(extractDir, "Excel"),
		OutputPath: noChangeZip,
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)
	assert.Equal(t, 7, res.Unchanged)
	assert.Equal(t, int64(len(baseBytes)), res.Size)
	assert.Equal(t, crc32.ChecksumIEEE(baseBytes), res.CRC32)
	assert.Equal(t, fmt.Sprintf("%08x", crc32.ChecksumIEEE(baseBytes)), res.CRC32Hex)
	wantMD5 := md5.Sum(baseBytes)
	assert.Equal(t, hex.EncodeToString(wantMD5[:]), res.MD5)

	gotNoChange, err := os.ReadFile(noChangeZip)
	require.NoError(t, err)
	assert.Equal(t, baseBytes, gotNoChange)
	assertNoLeftoverTempFiles(t, noChangeDir)

	inPlaceDir := t.TempDir()
	inPlaceNoChange := filepath.Join(inPlaceDir, "Excel.zip")
	require.NoError(t, os.WriteFile(inPlaceNoChange, baseBytes, 0o600))
	inPlaceRes, err := packer.Pack(ctx, packer.Request{
		Server:     resourceapi.ServerJapan,
		BasePath:   inPlaceNoChange,
		InputPath:  filepath.Join(extractDir, "Excel"),
		OutputPath: inPlaceNoChange,
	})
	require.NoError(t, err)
	assert.Empty(t, inPlaceRes.Modified)
	assert.Equal(t, 7, inPlaceRes.Unchanged)
	assert.Equal(t, res.Size, inPlaceRes.Size)
	assert.Equal(t, res.CRC32, inPlaceRes.CRC32)
	assert.Equal(t, res.MD5, inPlaceRes.MD5)

	gotInPlaceNoChange, err := os.ReadFile(inPlaceNoChange)
	require.NoError(t, err)
	assert.Equal(t, baseBytes, gotInPlaceNoChange)
	assertNoLeftoverTempFiles(t, inPlaceDir)
}

func TestPackZipSafeDifferentialEditAndInPlaceUpdate(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)
	baseBytes, err := os.ReadFile(baseZip)
	require.NoError(t, err)
	origRawEntries := readAllRawZipEntries(t, baseZip)

	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))
	extractedExcelDir := filepath.Join(extractDir, "Excel")

	emojiPath := filepath.Join(extractedExcelDir, "characterdialogemojiexceltable.json")
	emojiJSON, err := os.ReadFile(emojiPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		emojiPath,
		bytes.ReplaceAll(emojiJSON, []byte(`"emoji_jp"`), []byte(`"emoji_jp_modded"`)),
		0o600,
	))

	modDir := t.TempDir()
	modZip := filepath.Join(modDir, "Excel.zip")
	res, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: extractedExcelDir, OutputPath: modZip,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"characterdialogemojiexceltable.bytes"}, res.Modified)
	assert.Equal(t, 6, res.Unchanged)
	assertNoLeftoverTempFiles(t, modDir)

	modRawEntries := readAllRawZipEntries(t, modZip)
	for name, wantRaw := range origRawEntries {
		if name == "characterdialogemojiexceltable.bytes" {
			assert.NotEqual(t, wantRaw, modRawEntries[name])
			continue
		}
		assert.Equal(t, wantRaw, modRawEntries[name], "untouched entry %s raw bytes must not change", name)
	}

	reExtractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, modZip, reExtractDir))
	gotEmoji, err := os.ReadFile(filepath.Join(reExtractDir, "Excel", "characterdialogemojiexceltable.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotEmoji), `"emoji_jp_modded"`)

	gotRawCipher, err := os.ReadFile(filepath.Join(reExtractDir, "Excel", "rawcipher.json"))
	require.NoError(t, err)
	assert.Equal(t, []byte{0xde, 0xad, 0xbe, 0xef, 0x99, 0x88}, gotRawCipher)

	inPlaceZip := filepath.Join(t.TempDir(), "Excel.zip")
	require.NoError(t, os.WriteFile(inPlaceZip, baseBytes, 0o600))
	res, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: inPlaceZip, InputPath: emojiPath, OutputPath: inPlaceZip,
	})
	require.NoError(t, err)
	assertInPlaceZipModified(t, inPlaceZip, res, origRawEntries)

	assertZipEntryMethod(t, baseZip, "gachaselectpickupgroupexceltable.bytes", zip.Store)
	assertZipEntryMethod(t, modZip, "gachaselectpickupgroupexceltable.bytes", zip.Store)
	assertZipEntryMethod(t, modZip, "characterdialogemojiexceltable.bytes", zip.Deflate)
}

func assertInPlaceZipModified(
	t *testing.T,
	inPlaceZip string,
	res packer.Result,
	origRawEntries map[string][]byte,
) {
	t.Helper()
	assert.Equal(t, []string{"characterdialogemojiexceltable.bytes"}, res.Modified)
	assert.Equal(t, 6, res.Unchanged)
	assertNoLeftoverTempFiles(t, filepath.Dir(inPlaceZip))

	inPlaceBytes, err := os.ReadFile(inPlaceZip)
	require.NoError(t, err)
	assert.Equal(t, int64(len(inPlaceBytes)), res.Size)
	assert.Equal(t, crc32.ChecksumIEEE(inPlaceBytes), res.CRC32)
	assert.Equal(t, fmt.Sprintf("%08x", crc32.ChecksumIEEE(inPlaceBytes)), res.CRC32Hex)
	inPlaceMD5 := md5.Sum(inPlaceBytes)
	assert.Equal(t, hex.EncodeToString(inPlaceMD5[:]), res.MD5)

	inPlaceRawEntries := readAllRawZipEntries(t, inPlaceZip)
	for name, wantRaw := range origRawEntries {
		if name == "characterdialogemojiexceltable.bytes" {
			assert.NotEqual(t, wantRaw, inPlaceRawEntries[name])
			continue
		}
		assert.Equal(t, wantRaw, inPlaceRawEntries[name], "untouched in-place entry %s raw bytes must not change", name)
	}

	inPlaceReExtract := t.TempDir()
	extClient := extractor.New(resourceapi.ServerJapan)
	require.NoError(t, extClient.Extract(context.Background(), inPlaceZip, inPlaceReExtract))
	gotInPlaceEmoji, err := os.ReadFile(filepath.Join(inPlaceReExtract, "Excel", "characterdialogemojiexceltable.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotInPlaceEmoji), `"emoji_jp_modded"`)

	gotInPlaceRaw, err := os.ReadFile(filepath.Join(inPlaceReExtract, "Excel", "rawcipher.json"))
	require.NoError(t, err)
	assert.Equal(t, []byte{0xde, 0xad, 0xbe, 0xef, 0x99, 0x88}, gotInPlaceRaw)

	assertZipEntryMethod(t, inPlaceZip, "gachaselectpickupgroupexceltable.bytes", zip.Store)
	assertZipEntryMethod(t, inPlaceZip, "characterdialogemojiexceltable.bytes", zip.Deflate)
}

func TestPackZipPreservesStoreMethodOnModifiedEntry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)
	assertZipEntryMethod(t, baseZip, "gachaselectpickupgroupexceltable.bytes", zip.Store)

	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))
	gachaPath := filepath.Join(extractDir, "Excel", "gachaselectpickupgroupexceltable.json")
	gachaJSON, err := os.ReadFile(gachaPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		gachaPath,
		bytes.ReplaceAll(gachaJSON, []byte(`"pickup_orig"`), []byte(`"pickup_store_mod"`)),
		0o600,
	))

	storeOut := filepath.Join(t.TempDir(), "Excel.zip")
	storeRes, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: gachaPath, OutputPath: storeOut,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"gachaselectpickupgroupexceltable.bytes"}, storeRes.Modified)
	assertZipEntryMethod(t, storeOut, "gachaselectpickupgroupexceltable.bytes", zip.Store)

	reExtract := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, storeOut, reExtract))
	got, err := os.ReadFile(filepath.Join(reExtract, "Excel", "gachaselectpickupgroupexceltable.json"))
	require.NoError(t, err)
	assert.Contains(t, string(got), `"pickup_store_mod"`)
}

func assertZipEntryMethod(t *testing.T, zipPath, entryName string, wantMethod uint16) {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, zr.Close())
	}()
	for _, f := range zr.File {
		if f.Name == entryName {
			assert.Equal(t, wantMethod, f.Method, "entry %s compression method mismatch", entryName)
			return
		}
	}
	t.Fatalf("entry %s not found in %s", entryName, zipPath)
}

func TestPackZipRejectsRoundTripUnsafeTables(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)
	baseBytes, err := os.ReadFile(baseZip)
	require.NoError(t, err)

	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))
	extractedDir := filepath.Join(extractDir, "Excel")

	origConst, err := os.ReadFile(filepath.Join(extractedDir, "constcommonexceltable.json"))
	require.NoError(t, err)
	editedConst := mutateFirstRowField(t, origConst, "account_max_level", 999)

	cases := []struct {
		name       string
		fileName   string
		payload    []byte
		wantField  string
		wantReason string
	}{
		{
			name:      "negative_float_asymmetry",
			fileName:  "constcommonexceltable.json",
			payload:   editedConst,
			wantField: "data_list[0].cafe_camera_drag_threshold",
		},
		{
			name:       "missing_schema_fields",
			fileName:   "minigamecardexceltable.json",
			payload:    []byte(`{"data_list":[{"none":[2]}]}`),
			wantReason: "slot 1",
		},
		{
			name:      "raw_wire_string_drift",
			fileName:  "animatordatatable.json",
			payload:   []byte(`{"data_list":[{"default_state_name":"Run"}]}`),
			wantField: "data_list[0].default_state_name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			localBase := filepath.Join(t.TempDir(), "Excel.zip")
			require.NoError(t, os.WriteFile(localBase, baseBytes, 0o600))
			editedFile := filepath.Join(t.TempDir(), tc.fileName)
			require.NoError(t, os.WriteFile(editedFile, tc.payload, 0o600))

			_, packErr := packer.Pack(ctx, packer.Request{
				Server: resourceapi.ServerJapan, BasePath: localBase, InputPath: editedFile, OutputPath: localBase,
			})
			require.ErrorIs(t, packErr, packer.ErrRoundTripMismatch)
			var rtErr *packer.RoundTripError
			require.ErrorAs(t, packErr, &rtErr)
			if tc.wantField != "" {
				assert.Equal(t, tc.wantField, rtErr.Field)
			}
			if tc.wantReason != "" {
				assert.Contains(t, rtErr.Reason, tc.wantReason)
			}

			after, rErr := os.ReadFile(localBase)
			require.NoError(t, rErr)
			assert.Equal(t, baseBytes, after)
			assertNoLeftoverTempFiles(t, filepath.Dir(localBase))
		})
	}
}

func TestPackZipRejectsInvalidInputsAndNestedPack(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)

	rawEdit := filepath.Join(t.TempDir(), "localizeetcexceltable.json")
	require.NoError(t, os.WriteFile(rawEdit, []byte("modified-raw"), 0o600))
	_, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: rawEdit,
		OutputPath: filepath.Join(t.TempDir(), "Excel.zip"),
	})
	require.ErrorIs(t, err, packer.ErrSchemaNotFound)

	unknownFile := filepath.Join(t.TempDir(), "typo_table.json")
	require.NoError(t, os.WriteFile(unknownFile, []byte(`{"data_list":[]}`), 0o600))
	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: unknownFile,
		OutputPath: filepath.Join(t.TempDir(), "Excel.zip"),
	})
	require.ErrorIs(t, err, packer.ErrUnknownInput)

	badField := filepath.Join(t.TempDir(), "characterdialogemojiexceltable.json")
	require.NoError(t, os.WriteFile(badField, []byte(`{"data_list":[],"unknown_field":1}`), 0o600))
	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: badField,
		OutputPath: filepath.Join(t.TempDir(), "Excel.zip"),
	})
	require.Error(t, err)

	packPath := filepath.Join(t.TempDir(), "TablePatchPack_GroundGrid_00.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, wErr := zw.Create("inner.zip")
	require.NoError(t, wErr)
	_, wErr = w.Write([]byte("zip"))
	require.NoError(t, wErr)
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(packPath, buf.Bytes(), 0o600))

	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: packPath, InputPath: t.TempDir(),
		OutputPath: filepath.Join(t.TempDir(), "out.zip"),
	})
	require.ErrorIs(t, err, packer.ErrUnsupportedBase)
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func createEncryptedExcelDB(t *testing.T, spec encryptedDBSpec) {
	t.Helper()
	absPath, err := filepath.Abs(spec.path)
	require.NoError(t, err)

	q := url.Values{}
	if len(spec.key) > 0 {
		q.Set("_pragma_key", fmt.Sprintf("x'%x'", spec.key))
		q.Set("_pragma_cipher_page_size", "4096")
	}
	uriPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := (&url.URL{Scheme: "file", Path: uriPath, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close())
	}()
	for _, stmt := range spec.ddl {
		_, execErr := db.Exec(stmt)
		require.NoError(t, execErr)
	}
	for _, ins := range spec.inserts {
		_, execErr := db.Exec(ins.q, ins.args...)
		require.NoError(t, execErr)
	}
}

func buildGlobalExcelDBFixture(t *testing.T, key []byte) string {
	t.Helper()
	loc1, err := (&aronaexcel.AcademyLocationExcelDto{
		ID: 101, LocalizeEtcID: 201, PrefabPath: "Prefabs/Global1", OpenTeacherRank: 3,
	}).Marshal()
	require.NoError(t, err)
	loc2, err := (&aronaexcel.AcademyLocationExcelDto{
		ID: 102, LocalizeEtcID: 202, PrefabPath: "Prefabs/Global2", OpenTeacherRank: 6,
	}).Marshal()
	require.NoError(t, err)

	baseDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	createEncryptedExcelDB(t, encryptedDBSpec{
		path: baseDB,
		key:  key,
		ddl: []string{
			`CREATE TABLE "AcademyLocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
			`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?)`, []any{101, loc1}},
			{`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?)`, []any{102, loc2}},
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?, ?)`, []any{8001, buildExtraSlotGachaRow()}},
		},
	})
	return baseDB
}

func TestPackExcelDBEndToEndAndRoundTripRejection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	key := randomKey(t)
	baseDB := buildGlobalExcelDBFixture(t, key)
	origDBBytes, err := os.ReadFile(baseDB)
	require.NoError(t, err)

	extractDir := t.TempDir()
	extClient := extractor.New(resourceapi.ServerGlobal, extractor.WithKey(key))
	require.NoError(t, extClient.Extract(ctx, baseDB, extractDir))
	extractedDBDir := filepath.Join(extractDir, "ExcelDB")

	locFile := filepath.Join(extractedDBDir, "AcademyLocationExcel.json")
	locJSON, err := os.ReadFile(locFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		locFile,
		bytes.ReplaceAll(locJSON, []byte(`"Prefabs/Global2"`), []byte(`"Prefabs/Global2Edited"`)),
		0o600,
	))

	outDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	res, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerGlobal, BasePath: baseDB,
		InputPath: extractedDBDir, OutputPath: outDB, Key: key,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"AcademyLocationExcel"}, res.Modified)
	assert.Equal(t, 1, res.Unchanged)

	reExtractDir := t.TempDir()
	require.NoError(t, extClient.Extract(ctx, outDB, reExtractDir))
	gotLoc, err := os.ReadFile(filepath.Join(reExtractDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotLoc), `"Prefabs/Global2Edited"`)

	gachaFile := filepath.Join(extractedDBDir, "GachaSelectPickupGroupExcel.json")
	gachaJSON, err := os.ReadFile(gachaFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		gachaFile,
		bytes.ReplaceAll(gachaJSON, []byte(`8003`), []byte(`9999`)),
		0o600,
	))

	_, packErr := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerGlobal, BasePath: baseDB,
		InputPath: gachaFile, OutputPath: baseDB, Key: key,
	})
	require.ErrorIs(t, packErr, packer.ErrRoundTripMismatch)
	var rtErr *packer.RoundTripError
	require.ErrorAs(t, packErr, &rtErr)
	assert.Contains(t, rtErr.Reason, "slot 11")

	afterDBBytes, err := os.ReadFile(baseDB)
	require.NoError(t, err)
	assert.Equal(t, origDBBytes, afterDBBytes)

	assertGlobalExcelDBInPlaceSpecialPath(t, key, origDBBytes, locFile)
}

func assertGlobalExcelDBInPlaceSpecialPath(t *testing.T, key, origDBBytes []byte, locFile string) {
	t.Helper()
	ctx := context.Background()
	specialDir := filepath.Join(t.TempDir(), "global db #1 %25 % 日本語")
	require.NoError(t, os.MkdirAll(specialDir, 0o755))
	inPlaceDB := filepath.Join(specialDir, "ExcelDB.db")
	require.NoError(t, os.WriteFile(inPlaceDB, origDBBytes, 0o600))

	inPlaceRes, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerGlobal, BasePath: inPlaceDB,
		InputPath: locFile, OutputPath: inPlaceDB, Key: key,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"AcademyLocationExcel"}, inPlaceRes.Modified)
	assert.Equal(t, 1, inPlaceRes.Unchanged)
	assertNoLeftoverTempFiles(t, specialDir)

	inPlaceExtract := t.TempDir()
	extClient := extractor.New(resourceapi.ServerGlobal, extractor.WithKey(key))
	require.NoError(t, extClient.Extract(ctx, inPlaceDB, inPlaceExtract))
	gotInPlaceLoc, err := os.ReadFile(filepath.Join(inPlaceExtract, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotInPlaceLoc), `"Prefabs/Global2Edited"`)
}

func TestPackGlobalZipAndRejectsBattleDB(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	glTable := &aronaflatdata.ConstCommonExcelTableDto{
		DataList: []aronaflatdata.ConstCommonExcelDto{
			{AccountMaxLevel: 85, CafeCameraDragThreshold: -0.25},
		},
	}
	glWire, err := glTable.Marshal()
	require.NoError(t, err)
	glZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildEncryptedTableZip(t, glZip, []zipEntrySpec{
		{name: "constcommonexceltable.bytes", method: zip.Deflate, plain: table.EncryptFlatDataBytes(glTable, glWire)},
	})

	glExtract := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerGlobal).Extract(ctx, glZip, glExtract))
	glJSONPath := filepath.Join(glExtract, "Excel", "constcommonexceltable.json")
	glJSON, err := os.ReadFile(glJSONPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(glJSONPath, bytes.ReplaceAll(glJSON, []byte(`85`), []byte(`92`)), 0o600))

	glOut := filepath.Join(t.TempDir(), "Excel.zip")
	glRes, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerGlobal, BasePath: glZip, InputPath: glJSONPath, OutputPath: glOut,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"constcommonexceltable.bytes"}, glRes.Modified)

	glReExtract := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerGlobal).Extract(ctx, glOut, glReExtract))
	glGot, err := os.ReadFile(filepath.Join(glReExtract, "Excel", "constcommonexceltable.json"))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(glGot, &doc))
	list, ok := doc["data_list"].([]any)
	require.True(t, ok)
	require.Len(t, list, 1)
	row0, ok := list[0].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, float64(92), row0["account_max_level"], 0)

	battlePath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	require.NoError(t, os.WriteFile(battlePath, []byte("placeholder"), 0o600))
	_, battleErr := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerGlobal, BasePath: battlePath,
		InputPath: t.TempDir(), OutputPath: filepath.Join(t.TempDir(), "out.db"), Key: randomKey(t),
	})
	require.ErrorIs(t, battleErr, packer.ErrUnsupportedBase)
}

func TestPackZipRejectsOutputBasenameMismatchAndMixedCaseBytes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	rawUpper := encodeJapanFlatData(t, &planaflatdata.CharacterDialogEmojiExcelTableDto{
		DataList: []planaflatdata.CharacterDialogEmojiExcelDto{{GroupID: 1, LocalizeJp: "upper"}},
	})
	buildEncryptedTableZip(t, baseZip, []zipEntrySpec{
		{name: "characterdialogemojiexceltable.BYTES", method: zip.Deflate, plain: rawUpper},
	})

	// Mismatched output basename (including in the same directory as BasePath) must fail
	// before writing output and must never suggest overwriting BasePath.
	for _, tc := range []struct {
		dir  string
		name string
	}{
		{dir: filepath.Dir(baseZip), name: "Excel-modded.zip"},
		{dir: t.TempDir(), name: "excel.zip"},
	} {
		outPath := filepath.Join(tc.dir, tc.name)
		_, err := packer.Pack(ctx, packer.Request{
			Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: t.TempDir(), OutputPath: outPath,
		})
		require.ErrorIs(t, err, packer.ErrInvalidRequest)
		assert.NotContains(t, err.Error(), baseZip, "error guidance must not suggest overwriting BasePath")
		assert.Contains(t, err.Error(), filepath.Join("out", "Excel.zip"))
		assert.NotContains(t, err.Error(), `out\\Excel.zip`)
		_, statErr := os.Stat(outPath)
		require.ErrorIs(t, statErr, os.ErrNotExist)
		assertNoLeftoverTempFiles(t, tc.dir)
	}

	// Unmodified mixed-case .BYTES preserves raw bytes; modifying it fails with ErrSchemaNotFound.
	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))
	extractedPath := filepath.Join(extractDir, "Excel", "characterdialogemojiexceltable.json")

	unchangedOut := filepath.Join(t.TempDir(), "Excel.zip")
	res, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: extractedPath, OutputPath: unchangedOut,
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)

	modInput := filepath.Join(t.TempDir(), "characterdialogemojiexceltable.json")
	require.NoError(t, os.WriteFile(modInput, []byte(`{"data_list":[]}`), 0o600))
	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip, InputPath: modInput,
		OutputPath: filepath.Join(t.TempDir(), "Excel.zip"),
	})
	require.ErrorIs(t, err, packer.ErrSchemaNotFound)
}

func TestPackZipFormatOnlyNumberEquivalenceAndCorruptUntouchedEntry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildMixedExcelZipFixture(t, baseZip)
	baseBytes, err := os.ReadFile(baseZip)
	require.NoError(t, err)

	extractDir := t.TempDir()
	require.NoError(t, extractor.New(resourceapi.ServerJapan).Extract(ctx, baseZip, extractDir))
	constFile := filepath.Join(extractDir, "Excel", "constcommonexceltable.json")
	constJSON, err := os.ReadFile(constFile)
	require.NoError(t, err)
	reformatted := bytes.ReplaceAll(constJSON, []byte("-135000000"), []byte("-135000000.0"))
	require.NotEqual(t, constJSON, reformatted)
	require.NoError(t, os.WriteFile(constFile, reformatted, 0o600))

	outZip := filepath.Join(t.TempDir(), "Excel.zip")
	res, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: baseZip,
		InputPath: filepath.Join(extractDir, "Excel"), OutputPath: outZip,
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)
	gotOut, err := os.ReadFile(outZip)
	require.NoError(t, err)
	assert.Equal(t, baseBytes, gotOut)

	// Corrupt an untouched encrypted entry in the base ZIP -> both no-op copy and editing another entry must fail.
	corruptZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildCorruptUntouchedZip(t, corruptZip)
	origCorruptBytes, err := os.ReadFile(corruptZip)
	require.NoError(t, err)

	noopOut := filepath.Join(t.TempDir(), "Excel.zip")
	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: corruptZip, InputPath: t.TempDir(), OutputPath: noopOut,
	})
	require.ErrorIs(t, err, packer.ErrZipIntegrity)
	_, statErr := os.Stat(noopOut)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	assertNoLeftoverTempFiles(t, filepath.Dir(noopOut))

	emojiInput := filepath.Join(extractDir, "Excel", "characterdialogemojiexceltable.json")
	emojiJSON, err := os.ReadFile(emojiInput)
	require.NoError(t, err)
	editedEmoji := filepath.Join(t.TempDir(), "characterdialogemojiexceltable.json")
	require.NoError(t, os.WriteFile(
		editedEmoji, bytes.ReplaceAll(emojiJSON, []byte(`"emoji_jp"`), []byte(`"edited"`)), 0o600,
	))
	modOut := filepath.Join(t.TempDir(), "Excel.zip")
	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: corruptZip, InputPath: editedEmoji, OutputPath: modOut,
	})
	require.ErrorIs(t, err, packer.ErrZipIntegrity)
	_, statErr = os.Stat(modOut)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	assertNoLeftoverTempFiles(t, filepath.Dir(modOut))

	// Verification failure must leave an existing separate output and in-place base untouched and clean up temp files.
	assertCorruptZipPreservesOutputs(t, corruptZip, editedEmoji, origCorruptBytes)
}

func assertCorruptZipPreservesOutputs(t *testing.T, corruptZip, editedEmoji string, origCorruptBytes []byte) {
	t.Helper()
	ctx := context.Background()

	existingOutDir := t.TempDir()
	existingOut := filepath.Join(existingOutDir, "Excel.zip")
	sentinelBytes := []byte("pre-existing-output-must-not-change")
	require.NoError(t, os.WriteFile(existingOut, sentinelBytes, 0o600))
	_, err := packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: corruptZip, InputPath: editedEmoji, OutputPath: existingOut,
	})
	require.ErrorIs(t, err, packer.ErrZipIntegrity)
	gotExisting, err := os.ReadFile(existingOut)
	require.NoError(t, err)
	assert.Equal(t, sentinelBytes, gotExisting)
	assertNoLeftoverTempFiles(t, existingOutDir)

	_, err = packer.Pack(ctx, packer.Request{
		Server: resourceapi.ServerJapan, BasePath: corruptZip, InputPath: editedEmoji, OutputPath: corruptZip,
	})
	require.ErrorIs(t, err, packer.ErrZipIntegrity)
	gotCorruptAfter, err := os.ReadFile(corruptZip)
	require.NoError(t, err)
	assert.Equal(t, origCorruptBytes, gotCorruptAfter)
	assertNoLeftoverTempFiles(t, filepath.Dir(corruptZip))
}

func buildCorruptUntouchedZip(t *testing.T, zipPath string) {
	t.Helper()
	password := fbsutils.CreateZipPassword(filepath.Base(zipPath))
	emojiPlain := encodeJapanFlatData(t, &planaflatdata.CharacterDialogEmojiExcelTableDto{
		DataList: []planaflatdata.CharacterDialogEmojiExcelDto{{GroupID: 1001, LocalizeJp: "emoji_jp"}},
	})
	corruptPlain := []byte("untouched-corrupt-entry-payload")
	badCRC := crc32.ChecksumIEEE(corruptPlain) ^ 0x000000ff

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name: "characterdialogemojiexceltable.bytes", Method: zip.Deflate,
	}, emojiPlain, password))

	var cipherBuf bytes.Buffer
	encW, err := archive.NewZipCryptoWriter(&cipherBuf, password, byte(badCRC>>24))
	require.NoError(t, err)
	_, err = encW.Write(corruptPlain)
	require.NoError(t, err)
	fh := &zip.FileHeader{
		Name:               "untouched.json",
		Method:             zip.Store,
		Flags:              archive.FlagIsEncrypted,
		CRC32:              badCRC,
		CompressedSize64:   uint64(cipherBuf.Len()),
		UncompressedSize64: uint64(len(corruptPlain)),
	}
	rawW, err := zw.CreateRaw(fh)
	require.NoError(t, err)
	_, err = rawW.Write(cipherBuf.Bytes())
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0o600))
}
