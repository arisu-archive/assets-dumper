package exceldb_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/exceldb"
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	_ "github.com/mutecomm/go-sqlcipher/v4"

	planaexcel "github.com/arisu-archive/plana-flatbuffers/go/excel"
)

type sqlInsert struct {
	query string
	args  []any
}

type testDBSpec struct {
	path    string
	key     []byte
	ddl     []string
	inserts []sqlInsert
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func testSQLiteDSN(t *testing.T, dbPath string, key []byte, readOnly bool) string {
	t.Helper()
	absPath, err := filepath.Abs(dbPath)
	require.NoError(t, err)

	q := url.Values{}
	if len(key) > 0 {
		q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
		q.Set("_pragma_cipher_page_size", "4096")
	}
	if readOnly {
		q.Set("mode", "ro")
	}
	uriPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath, RawQuery: q.Encode()}).String()
}

func createTestDB(t *testing.T, spec testDBSpec) {
	t.Helper()
	db, err := sql.Open("sqlite3", testSQLiteDSN(t, spec.path, spec.key, false))
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close())
	}()

	for _, stmt := range spec.ddl {
		_, execErr := db.Exec(stmt)
		require.NoError(t, execErr)
	}
	for _, ins := range spec.inserts {
		_, execErr := db.Exec(ins.query, ins.args...)
		require.NoError(t, execErr)
	}
}

func queryRawBlobs(t *testing.T, dbPath string, key []byte, tableName string) [][]byte {
	t.Helper()
	db, err := sql.Open("sqlite3", testSQLiteDSN(t, dbPath, key, true))
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close())
	}()

	rows, err := db.Query(`SELECT "Bytes" FROM "` + tableName + `"`)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, rows.Close())
	}()

	var blobs [][]byte
	for rows.Next() {
		var b []byte
		require.NoError(t, rows.Scan(&b))
		blobs = append(blobs, bytes.Clone(b))
	}
	require.NoError(t, rows.Err())
	return blobs
}

func marshalExcel(t *testing.T, dto interface{ Marshal() ([]byte, error) }) []byte {
	t.Helper()
	raw, err := dto.Marshal()
	require.NoError(t, err)
	return raw
}

func assertNoTempOrJournalFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		name := e.Name()
		assert.False(t, strings.HasPrefix(name, ".atomic-"), "leftover temp file %s", name)
		assert.False(t, strings.HasSuffix(name, "-journal"), "leftover journal %s", name)
		assert.False(t, strings.HasSuffix(name, "-wal"), "leftover wal %s", name)
		assert.False(t, strings.HasSuffix(name, "-shm"), "leftover shm %s", name)
	}
}

type sampleExtractFixture struct {
	dbPath string
	row1   []byte
	row2   []byte
}

func buildSampleExtractDB(t *testing.T, key []byte) sampleExtractFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "ExcelDB.db")
	row1 := marshalExcel(t, &planaexcel.AcademyLocationExcelDto{
		ID: 101, LocalizeEtcID: 201, PrefabPath: "Prefabs/Loc1", OpenTeacherRank: 5,
	})
	row2 := marshalExcel(t, &planaexcel.AcademyLocationExcelDto{
		ID: 102, LocalizeEtcID: 202, PrefabPath: "Prefabs/Loc2", OpenTeacherRank: 10,
	})
	createTestDB(t, testDBSpec{
		path: dbPath,
		key:  key,
		ddl: []string{
			`CREATE TABLE "Academy_LocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
			`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
			`CREATE TABLE "UnknownCustomDBSchema" ("Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "Academy_LocationDBSchema" VALUES (?, ?)`, []any{101, row1}},
			{`INSERT INTO "Academy_LocationDBSchema" VALUES (?, ?)`, []any{102, row2}},
			{`INSERT INTO "UnknownCustomDBSchema" VALUES (?)`, []any{[]byte{1, 2, 3}}},
		},
	})
	return sampleExtractFixture{dbPath: dbPath, row1: row1, row2: row2}
}

func TestExtractStreamingFormatAndValidation(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	fix := buildSampleExtractDB(t, key)
	dbPath, row1, row2 := fix.dbPath, fix.row1, fix.row2

	outDir := t.TempDir()
	require.NoError(t, exceldb.Extract(context.Background(), exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: outDir, Key: key,
	}))

	decoded1, err := table.DecodeExcelRow(resourceapi.ServerJapan, "AcademyLocationExcel", row1)
	require.NoError(t, err)
	decoded2, err := table.DecodeExcelRow(resourceapi.ServerJapan, "AcademyLocationExcel", row2)
	require.NoError(t, err)
	wantLocJSON, err := json.MarshalIndent(map[string]any{"data_list": []any{decoded1, decoded2}}, "", "  ")
	require.NoError(t, err)
	gotLocJSON, err := os.ReadFile(filepath.Join(outDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.True(t, bytes.Equal(wantLocJSON, gotLocJSON), "streaming output must match exact MarshalIndent bytes")

	wantEmpty := "{\n  \"data_list\": null\n}"
	gotEmpty, err := os.ReadFile(filepath.Join(outDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	require.NoError(t, err)
	assert.Equal(t, wantEmpty, string(gotEmpty))

	gotUnknown, err := os.ReadFile(filepath.Join(outDir, "ExcelDB", "UnknownCustomExcel.json"))
	require.NoError(t, err)
	assert.Equal(t, wantEmpty, string(gotUnknown))
}

func TestExtractRejectsInvalidServerAndWrongKey(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	dbPath := buildSampleExtractDB(t, key).dbPath

	err := exceldb.Extract(context.Background(), exceldb.ExtractConfig{
		Server: resourceapi.ServerUnknown, InputPath: dbPath, OutputDir: t.TempDir(), Key: key,
	})
	require.ErrorIs(t, err, table.ErrUnknownServer)

	wrongKey := randomKey(t)
	err = exceldb.Extract(context.Background(), exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: t.TempDir(), Key: wrongKey,
	})
	require.ErrorIs(t, err, exceldb.ErrDBVerifyFailed)
	assert.NotContains(t, err.Error(), hex.EncodeToString(wrongKey))
	assert.NotContains(t, err.Error(), base64.StdEncoding.EncodeToString(wrongKey))
	assert.NotContains(t, err.Error(), "_pragma_key")
}

type packDBFixture struct {
	basePath  string
	locJSON   []byte
	gachaJSON []byte
}

func buildPackFixtureDB(t *testing.T, key []byte) packDBFixture {
	t.Helper()
	basePath := filepath.Join(t.TempDir(), "ExcelDB.db")
	loc1 := &planaexcel.AcademyLocationExcelDto{
		ID: 101, LocalizeEtcID: 201, PrefabPath: "Prefabs/Loc1", OpenTeacherRank: 5,
	}
	loc2 := &planaexcel.AcademyLocationExcelDto{
		ID: 102, LocalizeEtcID: 202, PrefabPath: "Prefabs/Loc2", OpenTeacherRank: 10,
	}
	gacha1 := &planaexcel.GachaSelectPickupGroupExcelDto{
		ID: 8001, GachaGroupID: 8002, CharacterID: 8003,
	}
	createTestDB(t, testDBSpec{
		path: basePath,
		key:  key,
		ddl: []string{
			`CREATE TABLE "AcademyLocationDBSchema" ("Id" INTEGER PRIMARY KEY, "LocalizeEtcId" INTEGER, "Bytes" BLOB)`,
			`CREATE INDEX "idx_loc_etc" ON "AcademyLocationDBSchema" ("LocalizeEtcId")`,
			`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB) WITHOUT ROWID`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?, ?)`, []any{101, 201, marshalExcel(t, loc1)}},
			{`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?, ?)`, []any{102, 202, marshalExcel(t, loc2)}},
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?, ?)`, []any{8001, marshalExcel(t, gacha1)}},
		},
	})

	extractDir := t.TempDir()
	require.NoError(t, exceldb.Extract(context.Background(), exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: basePath, OutputDir: extractDir, Key: key,
	}))
	locJSON, err := os.ReadFile(filepath.Join(extractDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	gachaJSON, err := os.ReadFile(filepath.Join(extractDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	require.NoError(t, err)
	return packDBFixture{basePath: basePath, locJSON: locJSON, gachaJSON: gachaJSON}
}

func TestPackUnmodifiedPreservesExactBytes(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	fix := buildPackFixtureDB(t, key)
	basePath, locJSON, gachaJSON := fix.basePath, fix.locJSON, fix.gachaJSON

	outDir := t.TempDir()
	outPath := filepath.Join(outDir, "ExcelDB.db")
	res, err := exceldb.Pack(context.Background(), exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: basePath, OutputPath: outPath, Key: key,
		Inputs: []exceldb.InputTable{
			{Name: "AcademyLocationExcel.json", Data: locJSON},
			{Name: "GachaSelectPickupGroupExcel.json", Data: gachaJSON},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)
	assert.Equal(t, 2, res.Unchanged)

	baseBytes, err := os.ReadFile(basePath)
	require.NoError(t, err)
	outBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	assert.Equal(t, baseBytes, outBytes)
	assertNoTempOrJournalFiles(t, outDir)
}

func TestPackSafeModificationRowIDAndWithoutRowID(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	fix := buildPackFixtureDB(t, key)
	basePath, locJSON, gachaJSON := fix.basePath, fix.locJSON, fix.gachaJSON
	origLocBlobs := queryRawBlobs(t, basePath, key, "AcademyLocationDBSchema")

	editedLoc := bytes.ReplaceAll(locJSON, []byte(`"Prefabs/Loc2"`), []byte(`"Prefabs/Loc2Mod"`))
	editedGacha := bytes.ReplaceAll(gachaJSON, []byte(`8003`), []byte(`9999`))

	modOutDir := t.TempDir()
	modOut := filepath.Join(modOutDir, "ExcelDB.db")
	res, err := exceldb.Pack(context.Background(), exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: basePath, OutputPath: modOut, Key: key,
		Inputs: []exceldb.InputTable{
			{Name: "AcademyLocationExcel.json", Data: editedLoc},
			{Name: "GachaSelectPickupGroupExcel.json", Data: editedGacha},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"AcademyLocationExcel", "GachaSelectPickupGroupExcel"}, res.Modified)
	assert.Equal(t, 0, res.Unchanged)
	assert.Positive(t, res.Size)
	assert.NotZero(t, res.CRC32)
	assert.Len(t, res.MD5, 32)
	assertNoTempOrJournalFiles(t, modOutDir)

	modLocBlobs := queryRawBlobs(t, modOut, key, "AcademyLocationDBSchema")
	require.Len(t, modLocBlobs, 2)
	assert.Equal(t, origLocBlobs[0], modLocBlobs[0])
	assert.NotEqual(t, origLocBlobs[1], modLocBlobs[1])

	reExtractDir := t.TempDir()
	require.NoError(t, exceldb.Extract(context.Background(), exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: modOut, OutputDir: reExtractDir, Key: key,
	}))
	gotLoc, err := os.ReadFile(filepath.Join(reExtractDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotLoc), `"Prefabs/Loc2Mod"`)
	assert.Contains(t, string(gotLoc), `"Prefabs/Loc1"`)

	gotGacha, err := os.ReadFile(filepath.Join(reExtractDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotGacha), `9999`)
}

func makeExcelDoc(t *testing.T, rows ...*planaexcel.AcademyLocationExcelDto) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(map[string]any{"data_list": rows}, "", "  ")
	require.NoError(t, err)
	return raw
}

func TestPackRejectsUnsafeEditsWithoutTouchingBase(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	basePath := buildPackFixtureDB(t, key).basePath
	origBaseBytes, err := os.ReadFile(basePath)
	require.NoError(t, err)

	loc1 := &planaexcel.AcademyLocationExcelDto{
		ID: 101, LocalizeEtcID: 201, PrefabPath: "Prefabs/Loc1", OpenTeacherRank: 5,
	}
	loc2 := &planaexcel.AcademyLocationExcelDto{
		ID: 102, LocalizeEtcID: 202, PrefabPath: "Prefabs/Loc2", OpenTeacherRank: 10,
	}
	editedPK := *loc1
	editedPK.ID = 999
	editedIndexed := *loc1
	editedIndexed.LocalizeEtcID = 999

	cases := []struct {
		name    string
		table   string
		data    []byte
		wantErr error
	}{
		{"add_row", "AcademyLocationExcel.json", makeExcelDoc(t, loc1, loc2, loc2), exceldb.ErrRowCountMismatch},
		{"delete_row", "AcademyLocationExcel.json", makeExcelDoc(t, loc1), exceldb.ErrRowCountMismatch},
		{"reorder_rows", "AcademyLocationExcel.json", makeExcelDoc(t, loc2, loc1), exceldb.ErrPrimaryKeyModified},
		{"modify_pk", "AcademyLocationExcel.json", makeExcelDoc(t, &editedPK, loc2), exceldb.ErrPrimaryKeyModified},
		{
			"modify_idx", "AcademyLocationExcel.json",
			makeExcelDoc(t, &editedIndexed, loc2), exceldb.ErrPrimaryKeyModified,
		},
		{"unknown_table", "DoesNotExistExcel.json", []byte(`{"data_list": []}`), exceldb.ErrUnknownInputTable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			localBase := filepath.Join(t.TempDir(), "ExcelDB.db")
			require.NoError(t, os.WriteFile(localBase, origBaseBytes, 0o600))

			_, packErr := exceldb.Pack(context.Background(), exceldb.PackRequest{
				Server: resourceapi.ServerJapan, BasePath: localBase, OutputPath: localBase, Key: key,
				Inputs: []exceldb.InputTable{{Name: tc.table, Data: tc.data}},
			})
			require.ErrorIs(t, packErr, tc.wantErr)

			afterBytes, readErr := os.ReadFile(localBase)
			require.NoError(t, readErr)
			assert.Equal(t, origBaseBytes, afterBytes)
			assertNoTempOrJournalFiles(t, filepath.Dir(localBase))
		})
	}
}

func TestPackRejectsBytesOnlyEditsAndTableCollisions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	key := randomKey(t)

	row1 := marshalExcel(t, &planaexcel.GachaSelectPickupGroupExcelDto{
		ID: 8001, GachaGroupID: 4000, CharacterID: 11001,
	})
	row2 := marshalExcel(t, &planaexcel.GachaSelectPickupGroupExcelDto{
		ID: 8002, GachaGroupID: 4000, CharacterID: 11002,
	})

	bytesOnlyDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	createTestDB(t, testDBSpec{
		path: bytesOnlyDB,
		key:  key,
		ddl:  []string{`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("Bytes" BLOB)`},
		inserts: []sqlInsert{
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?)`, []any{row1}},
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?)`, []any{row2}},
		},
	})
	origBytes, err := os.ReadFile(bytesOnlyDB)
	require.NoError(t, err)

	extractDir := t.TempDir()
	require.NoError(t, exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: bytesOnlyDB, OutputDir: extractDir, Key: key,
	}))
	origJSON, err := os.ReadFile(filepath.Join(extractDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	require.NoError(t, err)

	unchangedOut := filepath.Join(t.TempDir(), "ExcelDB.db")
	res, err := exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: bytesOnlyDB, OutputPath: unchangedOut, Key: key,
		Inputs: []exceldb.InputTable{{Name: "GachaSelectPickupGroupExcel.json", Data: origJSON}},
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)
	gotUnchanged, err := os.ReadFile(unchangedOut)
	require.NoError(t, err)
	assert.Equal(t, origBytes, gotUnchanged)

	editedJSON := bytes.Replace(origJSON, []byte("11002"), []byte("12002"), 1)
	_, err = exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: bytesOnlyDB, OutputPath: bytesOnlyDB, Key: key,
		Inputs: []exceldb.InputTable{{Name: "GachaSelectPickupGroupExcel.json", Data: editedJSON}},
	})
	require.ErrorIs(t, err, exceldb.ErrPrimaryKeyModified)
	afterBytes, err := os.ReadFile(bytesOnlyDB)
	require.NoError(t, err)
	assert.Equal(t, origBytes, afterBytes)

	collidingDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	createTestDB(t, testDBSpec{
		path: collidingDB,
		key:  key,
		ddl: []string{
			`CREATE TABLE "AcademyLocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
			`CREATE TABLE "Academy_LocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
		},
	})
	_, err = exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: collidingDB,
		OutputPath: filepath.Join(t.TempDir(), "ExcelDB.db"), Key: key,
	})
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)
}

func TestPackRejectsAmbiguousSharedKeyColumns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	key := randomKey(t)
	row1 := marshalExcel(t, &planaexcel.GachaSelectPickupGroupExcelDto{
		ID: 8001, GachaGroupID: 4000, CharacterID: 11001,
	})
	row2 := marshalExcel(t, &planaexcel.GachaSelectPickupGroupExcelDto{
		ID: 8002, GachaGroupID: 4000, CharacterID: 11002,
	})

	sharedDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	createTestDB(t, testDBSpec{
		path: sharedDB,
		key:  key,
		ddl: []string{
			`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("GachaGroupId" INTEGER NOT NULL, "Bytes" BLOB)`,
			`CREATE INDEX "idx_group" ON "GachaSelectPickupGroupDBSchema" ("GachaGroupId")`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?, ?)`, []any{4000, row1}},
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?, ?)`, []any{4000, row2}},
		},
	})
	origBytes, err := os.ReadFile(sharedDB)
	require.NoError(t, err)

	extractDir := t.TempDir()
	require.NoError(t, exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: sharedDB, OutputDir: extractDir, Key: key,
	}))
	origJSON, err := os.ReadFile(filepath.Join(extractDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	require.NoError(t, err)

	unchangedOut := filepath.Join(t.TempDir(), "ExcelDB.db")
	res, err := exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: sharedDB, OutputPath: unchangedOut, Key: key,
		Inputs: []exceldb.InputTable{{Name: "GachaSelectPickupGroupExcel.json", Data: origJSON}},
	})
	require.NoError(t, err)
	assert.Empty(t, res.Modified)
	gotUnchanged, err := os.ReadFile(unchangedOut)
	require.NoError(t, err)
	assert.Equal(t, origBytes, gotUnchanged)

	var doc struct {
		Rows []json.RawMessage `json:"data_list"`
	}
	require.NoError(t, json.Unmarshal(origJSON, &doc))
	require.Len(t, doc.Rows, 2)
	doc.Rows[0], doc.Rows[1] = doc.Rows[1], doc.Rows[0]
	swapped, err := json.Marshal(doc)
	require.NoError(t, err)

	_, err = exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: sharedDB, OutputPath: sharedDB, Key: key,
		Inputs: []exceldb.InputTable{{Name: "GachaSelectPickupGroupExcel.json", Data: swapped}},
	})
	require.ErrorIs(t, err, exceldb.ErrPrimaryKeyModified)
	assert.Contains(t, err.Error(), "ambiguous row identity")

	afterBytes, err := os.ReadFile(sharedDB)
	require.NoError(t, err)
	assert.Equal(t, origBytes, afterBytes)
}

func TestJSONSemanticallyEqualExactNumbers(t *testing.T) {
	t.Parallel()

	eqCases := [][2]string{
		{`{"v": -0.25}`, `{"v": -0.250}`},
		{`{"v": -0.25}`, `{"v": -2.5e-1}`},
		{`{"v": -135000000}`, `{"v": -135000000.0}`},
		{`{"v": -135000000}`, `{"v": -1.35e8}`},
		{`{"id": 9223372036854775807}`, `{"id": 9223372036854775807.0}`},
	}
	for _, tc := range eqCases {
		eq, err := exceldb.JSONSemanticallyEqual([]byte(tc[0]), []byte(tc[1]))
		require.NoError(t, err)
		assert.True(t, eq, "expected %s == %s", tc[0], tc[1])
	}

	neqCases := [][2]string{
		{`{"id": 9007199254740993}`, `{"id": 9007199254740992}`},
		{`{"id": 9223372036854775807}`, `{"id": 9223372036854775806}`},
		{`{"v": -0.25}`, `{"v": 0.25}`},
	}
	for _, tc := range neqCases {
		eq, err := exceldb.JSONSemanticallyEqual([]byte(tc[0]), []byte(tc[1]))
		require.NoError(t, err)
		assert.False(t, eq, "expected %s != %s", tc[0], tc[1])
	}
}

func assertNoDBSecretLeak(t *testing.T, msg string, keys ...[]byte) {
	t.Helper()
	for _, key := range keys {
		if len(key) == 0 {
			continue
		}
		assert.NotContains(t, msg, string(key))
		assert.NotContains(t, msg, hex.EncodeToString(key))
		assert.NotContains(t, msg, strings.ToUpper(hex.EncodeToString(key)))
		assert.NotContains(t, msg, base64.StdEncoding.EncodeToString(key))
	}
	assert.NotContains(t, msg, "_pragma_key")
	assert.NotContains(t, msg, "_pragma_cipher_page_size")
	assert.NotContains(t, msg, "mode=ro")
}

func TestSpecialPathRoundTripReadOnlyAndCancel(t *testing.T) {
	t.Parallel()

	dirNames := []string{
		"excel dir #1 %25 % 日本語",
	}
	if runtime.GOOS != "windows" {
		dirNames = append(dirNames, `back\slash #1 %25 日本語`)
	}

	for _, dirName := range dirNames {
		t.Run(dirName, func(t *testing.T) {
			t.Parallel()
			runSpecialPathExcelDBCase(t, dirName)
		})
	}
}

func runSpecialPathExcelDBCase(t *testing.T, dirName string) {
	t.Helper()

	key := randomKey(t)
	specialDir := filepath.Join(t.TempDir(), dirName)
	require.NoError(t, os.MkdirAll(specialDir, 0o755))

	dbPath := filepath.Join(specialDir, "ExcelDB.db")
	row1 := marshalExcel(t, &planaexcel.AcademyLocationExcelDto{
		ID: 101, LocalizeEtcID: 201, PrefabPath: "Prefabs/SpecialOrig", OpenTeacherRank: 5,
	})
	createTestDB(t, testDBSpec{
		path: dbPath,
		key:  key,
		ddl: []string{
			`CREATE TABLE "AcademyLocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?)`, []any{101, row1}},
		},
	})

	origDBBytes := assertSpecialPathDBOnDisk(t, specialDir, dbPath)
	extractedJSON := assertSpecialPathReadOnlyExtract(t, dbPath, key, origDBBytes)
	assertSpecialPathPackAndErrors(t, dbPath, key, extractedJSON)
}

func assertSpecialPathDBOnDisk(t *testing.T, specialDir, dbPath string) []byte {
	t.Helper()
	info, err := os.Stat(dbPath)
	require.NoError(t, err)
	assert.False(t, info.IsDir())
	assert.Positive(t, info.Size())

	origDBBytes, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	dirEntries, err := os.ReadDir(specialDir)
	require.NoError(t, err)
	require.Len(t, dirEntries, 1)
	assert.Equal(t, filepath.Base(dbPath), dirEntries[0].Name())
	return origDBBytes
}

func assertSpecialPathReadOnlyExtract(t *testing.T, dbPath string, key, origDBBytes []byte) []byte {
	t.Helper()
	ctx := context.Background()
	specialDir := filepath.Dir(dbPath)

	// Read-only entry must not create an empty database when missing.
	missingPath := filepath.Join(specialDir, "MissingDB.db")
	err := exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: missingPath, OutputDir: t.TempDir(), Key: key,
	})
	require.ErrorIs(t, err, exceldb.ErrDBOpenFailed)
	assertNoDBSecretLeak(t, err.Error(), key)
	_, statErr := os.Stat(missingPath)
	require.ErrorIs(t, statErr, os.ErrNotExist)

	// Read-only SQLite URI (mode=ro) must refuse writes even on a writable file.
	roDB, err := sql.Open("sqlite3", testSQLiteDSN(t, dbPath, key, true))
	require.NoError(t, err)
	_, writeErr := roDB.Exec(`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?)`, 999, []byte{1})
	require.Error(t, writeErr)
	require.NoError(t, roDB.Close())

	// Read-only open must work on a 0400 file and leave bytes and directory untouched.
	require.NoError(t, os.Chmod(dbPath, 0o400))
	t.Cleanup(func() {
		_ = os.Chmod(dbPath, 0o600)
	})

	outDir := t.TempDir()
	require.NoError(t, exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: outDir, Key: key,
	}))
	extractedJSON, err := os.ReadFile(filepath.Join(outDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(extractedJSON), `"Prefabs/SpecialOrig"`)

	afterExtractBytes, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	assert.Equal(t, origDBBytes, afterExtractBytes)
	assertNoTempOrJournalFiles(t, specialDir)
	return extractedJSON
}

func assertSpecialPathPackAndErrors(t *testing.T, dbPath string, key, extractedJSON []byte) {
	t.Helper()
	ctx := context.Background()
	specialDir := filepath.Dir(dbPath)
	dirName := filepath.Base(specialDir)

	editedJSON := bytes.ReplaceAll(
		extractedJSON,
		[]byte(`"Prefabs/SpecialOrig"`),
		[]byte(`"Prefabs/SpecialEdited"`),
	)
	separateDir := filepath.Join(t.TempDir(), dirName)
	require.NoError(t, os.MkdirAll(separateDir, 0o755))
	separateOut := filepath.Join(separateDir, "ExcelDB.db")
	res, err := exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: dbPath, OutputPath: separateOut, Key: key,
		Inputs: []exceldb.InputTable{{Name: "AcademyLocationExcel.json", Data: editedJSON}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"AcademyLocationExcel"}, res.Modified)
	assertNoTempOrJournalFiles(t, separateDir)

	require.NoError(t, os.Chmod(dbPath, 0o600))
	res, err = exceldb.Pack(ctx, exceldb.PackRequest{
		Server: resourceapi.ServerJapan, BasePath: dbPath, OutputPath: dbPath, Key: key,
		Inputs: []exceldb.InputTable{{Name: "AcademyLocationExcel.json", Data: editedJSON}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"AcademyLocationExcel"}, res.Modified)
	assertNoTempOrJournalFiles(t, specialDir)

	reExtractDir := t.TempDir()
	require.NoError(t, exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: reExtractDir, Key: key,
	}))
	gotEdited, err := os.ReadFile(filepath.Join(reExtractDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotEdited), `"Prefabs/SpecialEdited"`)
	require.Len(t, queryRawBlobs(t, dbPath, key, "AcademyLocationDBSchema"), 1)

	wrongKey := randomKey(t)
	err = exceldb.Extract(ctx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: t.TempDir(), Key: wrongKey,
	})
	require.ErrorIs(t, err, exceldb.ErrDBVerifyFailed)
	assertNoDBSecretLeak(t, err.Error(), key, wrongKey)

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	err = exceldb.Extract(canceledCtx, exceldb.ExtractConfig{
		Server: resourceapi.ServerJapan, InputPath: dbPath, OutputDir: t.TempDir(), Key: key,
	})
	require.ErrorIs(t, err, context.Canceled)
	assertNoDBSecretLeak(t, err.Error(), key)
}
