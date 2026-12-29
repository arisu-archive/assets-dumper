package extractor_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	_ "github.com/mutecomm/go-sqlcipher/v4"

	aronabattle "github.com/arisu-archive/arona-dao/battle"
	aronaflatdata "github.com/arisu-archive/arona-flatbuffers/go/flatdata"
	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	memorypack "github.com/arisu-archive/memorypack-go/v2"
	planabattle "github.com/arisu-archive/plana-dao/battle"
	planaexcel "github.com/arisu-archive/plana-flatbuffers/go/excel"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

type sqlInsert struct {
	query string
	args  []any
}

type dbFixtureSpec struct {
	path    string
	key     []byte
	ddl     []string
	inserts []sqlInsert
}

type logicEffectDoc struct {
	DataList []logicEffectDocRow `json:"data_list"`
}

type logicEffectDocRow struct {
	GroupID string         `json:"GroupId"`
	Level   int32          `json:"Level"`
	Data    map[string]any `json:"Data"`
}

type keyedSkillDoc struct {
	DataList []keyedSkillDocRow `json:"data_list"`
}

type keyedSkillDocRow struct {
	Key  string         `json:"Key"`
	Data map[string]any `json:"Data"`
}

type regionTestCase struct {
	name         string
	server       resourceapi.Server
	encodeLogic  func(*testing.T, string, int32, int64) []byte
	encodeSkill  func(*testing.T, string, int32) []byte
	encodeVisual func(*testing.T, string) []byte
}

type adjacentEntry struct {
	zipEntry  string
	excelName string
}

type testZipCryptoKeys [3]uint32

func strPtr(s string) *string {
	return &s
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func assertNoSecretLeak(t *testing.T, text string, key []byte) {
	t.Helper()
	if len(key) > 0 {
		assert.NotContains(t, text, string(key))
		assert.NotContains(t, text, hex.EncodeToString(key))
		assert.NotContains(t, text, strings.ToUpper(hex.EncodeToString(key)))
		assert.NotContains(t, text, base64.StdEncoding.EncodeToString(key))
	}
	assert.NotContains(t, text, "_pragma_key")
	assert.NotContains(t, text, "_pragma_cipher_page_size")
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

func assertNoSpoolLeaks(t *testing.T, tmpRoot string) {
	t.Helper()
	entries, err := os.ReadDir(tmpRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(
			t,
			strings.HasPrefix(entry.Name(), "assets-dumper-battle-"),
			"leftover battle spool entry found: %s", entry.Name(),
		)
	}
}

func createEncryptedDB(t *testing.T, spec dbFixtureSpec) {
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
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     uriPath,
		RawQuery: q.Encode(),
	}).String()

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
		_, execErr := db.Exec(ins.query, ins.args...)
		require.NoError(t, execErr)
	}
}

func encodeJapanLogicEffect(t *testing.T, groupID string, level int32, limitAmount int64) []byte {
	t.Helper()
	var dao planabattle.LogicEffectDAO = &planabattle.AccumulateDamageFromTargetsEffectDAO{
		LogicEffectDAOBase: planabattle.LogicEffectDAOBase{
			Level:      level,
			GroupId:    strPtr(groupID),
			Category:   planaflatdata.LogicEffectCategoryBuff,
			TemplateId: strPtr("AccumulateDamageFromTargets"),
		},
		LimitSourceStat: planaflatdata.StatTypeAttackPower,
		LimitAmount:     limitAmount,
	}
	raw, err := memorypack.Serialize(&dao)
	require.NoError(t, err)
	return raw
}

func encodeGlobalLogicEffect(t *testing.T, groupID string, level int32, limitAmount int64) []byte {
	t.Helper()
	var dao aronabattle.LogicEffectDAO = &aronabattle.AccumulateDamageFromTargetsEffectDAO{
		LogicEffectDAOBase: aronabattle.LogicEffectDAOBase{
			Level:      level,
			GroupId:    strPtr(groupID),
			Category:   aronaflatdata.LogicEffectCategoryBuff,
			TemplateId: strPtr("AccumulateDamageFromTargets"),
		},
		LimitSourceStat: aronaflatdata.StatTypeAttackPower,
		LimitAmount:     limitAmount,
	}
	raw, err := memorypack.Serialize(&dao)
	require.NoError(t, err)
	return raw
}

func encodeJapanSkillLogic(t *testing.T, key string, duration int32) []byte {
	t.Helper()
	var dao planabattle.SkillLogicDAO = &planabattle.PassiveSkillDAO{
		SkillLogicDAOBase: planabattle.SkillLogicDAOBase{
			Name:         strPtr("Passive_" + key),
			SkillDataKey: strPtr(key),
		},
		Duration:        duration,
		MaxTriggerCount: 3,
	}
	raw, err := memorypack.Serialize(&dao)
	require.NoError(t, err)
	return raw
}

func encodeGlobalSkillLogic(t *testing.T, key string, duration int32) []byte {
	t.Helper()
	var dao aronabattle.SkillLogicDAO = &aronabattle.PassiveSkillDAO{
		SkillLogicDAOBase: aronabattle.SkillLogicDAOBase{
			Name:         strPtr("Passive_" + key),
			SkillDataKey: strPtr(key),
		},
		Duration:        duration,
		MaxTriggerCount: 3,
	}
	raw, err := memorypack.Serialize(&dao)
	require.NoError(t, err)
	return raw
}

func encodeJapanSkillVisual(t *testing.T, key string) []byte {
	t.Helper()
	dao := &planabattle.SkillVisualDAO{
		Name:            strPtr("Visual_" + key),
		VisualDataKey:   strPtr(key),
		GuidePrefabPath: strPtr("Prefabs/Guide/" + key),
	}
	raw, err := memorypack.Serialize(dao)
	require.NoError(t, err)
	return raw
}

func encodeGlobalSkillVisual(t *testing.T, key string) []byte {
	t.Helper()
	dao := &aronabattle.SkillVisualDAO{
		Name:            strPtr("Visual_" + key),
		VisualDataKey:   strPtr(key),
		GuidePrefabPath: strPtr("Prefabs/Guide/" + key),
	}
	raw, err := memorypack.Serialize(dao)
	require.NoError(t, err)
	return raw
}

func hashDirectoryFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	hashes := make(map[string]string)
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(data)
		hashes[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	require.NoError(t, err)
	return hashes
}

func populateRegionBattleFixtures(t *testing.T, tc regionTestCase, key []byte) [2]string {
	t.Helper()
	dirs := [2]string{t.TempDir(), t.TempDir()}
	populateLogicEffectFixtures(t, tc, key, dirs)
	populateSkillFixtures(t, tc, key, dirs)
	return dirs
}

func populateLogicEffectFixtures(t *testing.T, tc regionTestCase, key []byte, dirs [2]string) {
	t.Helper()
	blobL1 := tc.encodeLogic(t, "CH0346_Ex01_Effect03", 2, 1)
	blobL2 := tc.encodeLogic(t, "CH0346_Ex01_Effect03", 10, 1)
	blobNPC := tc.encodeLogic(t, "NPC_Effect01", 1, 7)

	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[0], "LogicEffectDataDBSchema.db"),
		key:  key,
		ddl: []string{
			`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			`CREATE TABLE "LogicEffect_NPC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			`CREATE TABLE "LogicEffect_Empty" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"CH0346_Ex01_Effect03", 10, blobL2}},
			{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"CH0346_Ex01_Effect03", 2, blobL1}},
			{`INSERT INTO "LogicEffect_NPC" VALUES (?, ?, ?)`, []any{"NPC_Effect01", 1, blobNPC}},
		},
	})
	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[1], "LogicEffectDataDBSchema.db"),
		key:  key,
		ddl: []string{
			`CREATE TABLE "LogicEffect_Empty" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			`CREATE TABLE "LogicEffect_NPC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "LogicEffect_NPC" VALUES (?, ?, ?)`, []any{"NPC_Effect01", 1, blobNPC}},
			{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"CH0346_Ex01_Effect03", 2, blobL1}},
			{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"CH0346_Ex01_Effect03", 10, blobL2}},
		},
	})
}

func populateSkillFixtures(t *testing.T, tc regionTestCase, key []byte, dirs [2]string) {
	t.Helper()
	sBlob1 := tc.encodeSkill(t, "Skill_A", 120)
	sBlob2 := tc.encodeSkill(t, "Skill_B", 240)
	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[0], "LevelSkillDataDBSchema.db"),
		key:  key,
		ddl: []string{
			`CREATE TABLE "Student" ("Key" TEXT, "Bytes" BLOB)`,
			`CREATE TABLE "Enemy" ("Key" TEXT, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "Student" VALUES (?, ?)`, []any{"Skill_B", sBlob2}},
			{`INSERT INTO "Student" VALUES (?, ?)`, []any{"Skill_A", sBlob1}},
		},
	})
	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[1], "LevelSkillDataDBSchema.db"),
		key:  key,
		ddl: []string{
			`CREATE TABLE "Enemy" ("Key" TEXT, "Bytes" BLOB)`,
			`CREATE TABLE "Student" ("Key" TEXT, "Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "Student" VALUES (?, ?)`, []any{"Skill_A", sBlob1}},
			{`INSERT INTO "Student" VALUES (?, ?)`, []any{"Skill_B", sBlob2}},
		},
	})

	vBlob1 := tc.encodeVisual(t, "Vis_01")
	vBlob2 := tc.encodeVisual(t, "Vis_02")
	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[0], "SkillVisualEffectDataDBSchema.db"),
		key:  key,
		ddl:  []string{`CREATE TABLE "Common" ("Key" TEXT, "Bytes" BLOB)`},
		inserts: []sqlInsert{
			{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_02", vBlob2}},
			{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_01", vBlob1}},
		},
	})
	createEncryptedDB(t, dbFixtureSpec{
		path: filepath.Join(dirs[1], "SkillVisualEffectDataDBSchema.db"),
		key:  key,
		ddl:  []string{`CREATE TABLE "Common" ("Key" TEXT, "Bytes" BLOB)`},
		inserts: []sqlInsert{
			{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_01", vBlob1}},
			{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_02", vBlob2}},
		},
	})
}

func assertExtractedBattleOutputs(t *testing.T, outDir string, key []byte) {
	t.Helper()
	pcBytes, err := os.ReadFile(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_PC.json"))
	require.NoError(t, err)
	assertNoSecretLeak(t, string(pcBytes), key)

	var pcDoc logicEffectDoc
	require.NoError(t, json.Unmarshal(pcBytes, &pcDoc))
	require.Len(t, pcDoc.DataList, 2)
	assert.Equal(t, int32(2), pcDoc.DataList[0].Level)
	assert.Equal(t, int32(10), pcDoc.DataList[1].Level)
	assert.Equal(t, "AccumulateDamageFromTargetsEffectDAO", pcDoc.DataList[0].Data["$type"])
	assert.InDelta(t, float64(2), pcDoc.DataList[0].Data["LimitSourceStat"], 0)
	assert.InDelta(t, float64(1), pcDoc.DataList[0].Data["LimitAmount"], 0)

	emptyBytes, err := os.ReadFile(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_Empty.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"data_list": []}`, string(emptyBytes))
	assert.Contains(t, string(emptyBytes), `"data_list": []`)

	skillBytes, err := os.ReadFile(filepath.Join(outDir, "LevelSkillDataDBSchema", "Student.json"))
	require.NoError(t, err)
	var skillDoc keyedSkillDoc
	require.NoError(t, json.Unmarshal(skillBytes, &skillDoc))
	require.Len(t, skillDoc.DataList, 2)
	assert.Equal(t, "Skill_A", skillDoc.DataList[0].Key)
	assert.Equal(t, "PassiveSkillDAO", skillDoc.DataList[0].Data["$type"])

	visBytes, err := os.ReadFile(filepath.Join(outDir, "SkillVisualEffectDataDBSchema", "Common.json"))
	require.NoError(t, err)
	var visDoc keyedSkillDoc
	require.NoError(t, json.Unmarshal(visBytes, &visDoc))
	require.Len(t, visDoc.DataList, 2)
	assert.Equal(t, "Vis_01", visDoc.DataList[0].Key)
	assert.Equal(t, "Vis_01", visDoc.DataList[0].Data["VisualDataKey"])
}

func TestBattleExtractionBothRegionsAndDeterminism(t *testing.T) {
	spoolTmp := setTestTempDir(t)

	regions := []regionTestCase{
		{
			name:         "japan",
			server:       resourceapi.ServerJapan,
			encodeLogic:  encodeJapanLogicEffect,
			encodeSkill:  encodeJapanSkillLogic,
			encodeVisual: encodeJapanSkillVisual,
		},
		{
			name:         "global",
			server:       resourceapi.ServerGlobal,
			encodeLogic:  encodeGlobalLogicEffect,
			encodeSkill:  encodeGlobalSkillLogic,
			encodeVisual: encodeGlobalSkillVisual,
		},
	}

	for _, tc := range regions {
		t.Run(tc.name, func(t *testing.T) {
			key := randomKey(t)
			dirs := populateRegionBattleFixtures(t, tc, key)
			inA, inB := dirs[0], dirs[1]

			rawA, err := os.ReadFile(filepath.Join(inA, "LogicEffectDataDBSchema.db"))
			require.NoError(t, err)
			rawB, err := os.ReadFile(filepath.Join(inB, "LogicEffectDataDBSchema.db"))
			require.NoError(t, err)
			require.NotEqual(t, rawA[:16], rawB[:16], "expected fresh random SQLCipher salts")

			outA := t.TempDir()
			outB := t.TempDir()
			client := extractor.New(tc.server, extractor.WithKey(key))
			require.NoError(t, client.Extract(context.Background(), inA, outA))
			require.NoError(t, client.Extract(context.Background(), inB, outB))

			hashesA := hashDirectoryFiles(t, outA)
			hashesB := hashDirectoryFiles(t, outB)
			require.Equal(t, hashesA, hashesB, "re-encrypted and reordered battle DBs must match")
			require.Len(t, hashesA, 6)

			assertExtractedBattleOutputs(t, outA, key)
			assertNoSpoolLeaks(t, spoolTmp)
		})
	}
}

func TestBattleExtractionAuthAndMetadataFailures(t *testing.T) {
	spoolTmp := setTestTempDir(t)
	validKey := randomKey(t)
	wrongKey := randomKey(t)

	t.Run("missing key rejects battle DB without falling back", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
		createEncryptedDB(t, dbFixtureSpec{
			path: dbPath,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`},
		})
		err := extractor.New(resourceapi.ServerJapan).Extract(context.Background(), dbPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleMissingKey)
		assertNoSpoolLeaks(t, spoolTmp)
	})

	t.Run("wrong key fails without leaking key or DSN", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
		createEncryptedDB(t, dbFixtureSpec{
			path: dbPath,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`},
		})
		err := extractor.New(resourceapi.ServerJapan, extractor.WithKey(wrongKey)).
			Extract(context.Background(), dbPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleDBVerifyFailed)
		assertNoSecretLeak(t, err.Error(), wrongKey)
		assertNoSecretLeak(t, err.Error(), validKey)
		assertNoSpoolLeaks(t, spoolTmp)
	})

	t.Run("empty database and unknown extra column fail", func(t *testing.T) {
		emptyDB := filepath.Join(t.TempDir(), "LevelSkillDataDBSchema.db")
		createEncryptedDB(t, dbFixtureSpec{
			path: emptyDB,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "_tmp" (x INTEGER)`, `DROP TABLE "_tmp"`},
		})
		err := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
			Extract(context.Background(), emptyDB, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleNoTables)

		extraColDB := filepath.Join(t.TempDir(), "LevelSkillDataDBSchema.db")
		createEncryptedDB(t, dbFixtureSpec{
			path: extraColDB,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "Student" ("Key" TEXT, "Bytes" BLOB, "Extra" TEXT)`},
		})
		err = extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
			Extract(context.Background(), extraColDB, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleInvalidMetadata)
		assertNoSpoolLeaks(t, spoolTmp)
	})
}

func TestBattleExtractionRowAndIdentityFailures(t *testing.T) {
	spoolTmp := setTestTempDir(t)
	validKey := randomKey(t)

	t.Run("duplicate keys fail", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
		blob := encodeJapanLogicEffect(t, "DupGroup", 1, 0)
		createEncryptedDB(t, dbFixtureSpec{
			path: dbPath,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`},
			inserts: []sqlInsert{
				{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"DupGroup", 1, blob}},
				{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"DupGroup", 1, blob}},
			},
		})
		err := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
			Extract(context.Background(), dbPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleDuplicateKey)
		assertNoSpoolLeaks(t, spoolTmp)
	})

	t.Run("identity mismatch fails", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
		blob := encodeJapanLogicEffect(t, "RealGroup", 1, 0)
		createEncryptedDB(t, dbFixtureSpec{
			path: dbPath,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`},
			inserts: []sqlInsert{
				{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"WrongGroup", 1, blob}},
			},
		})
		err := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
			Extract(context.Background(), dbPath, t.TempDir())
		require.ErrorIs(t, err, extractor.ErrBattleIdentityMismatch)
		assertNoSpoolLeaks(t, spoolTmp)
	})
}

func TestBattleExtractionInvalidRowStorageFailures(t *testing.T) {
	spoolTmp := setTestTempDir(t)
	validKey := randomKey(t)

	cases := []struct {
		name   string
		file   string
		ddl    string
		insert sqlInsert
	}{
		{
			name:   "null_group_id",
			file:   "LogicEffectDataDBSchema.db",
			ddl:    `CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			insert: sqlInsert{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{nil, 1, []byte{1}}},
		},
		{
			name:   "float_level",
			file:   "LogicEffectDataDBSchema.db",
			ddl:    `CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`,
			insert: sqlInsert{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"G1", 1.5, []byte{1}}},
		},
		{
			name:   "null_key",
			file:   "SkillVisualEffectDataDBSchema.db",
			ddl:    `CREATE TABLE "Common" ("Key" TEXT, "Bytes" BLOB)`,
			insert: sqlInsert{`INSERT INTO "Common" VALUES (?, ?)`, []any{nil, []byte{1}}},
		},
		{
			name:   "empty_bytes",
			file:   "LevelSkillDataDBSchema.db",
			ddl:    `CREATE TABLE "Student" ("Key" TEXT, "Bytes" BLOB)`,
			insert: sqlInsert{`INSERT INTO "Student" VALUES (?, ?)`, []any{"K1", []byte{}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.file)
			createEncryptedDB(t, dbFixtureSpec{
				path:    dbPath,
				key:     validKey,
				ddl:     []string{tc.ddl},
				inserts: []sqlInsert{tc.insert},
			})
			err := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
				Extract(context.Background(), dbPath, t.TempDir())
			require.ErrorIs(t, err, extractor.ErrBattleInvalidRow)
			assertNoSecretLeak(t, err.Error(), validKey)
			assertNoSpoolLeaks(t, spoolTmp)
		})
	}
}

func TestBattleExtractionDecodeAndSaveCleanupFailures(t *testing.T) {
	spoolTmp := setTestTempDir(t)
	validKey := randomKey(t)

	validBlob := encodeJapanSkillVisual(t, "Vis_01")
	trailingBlob := append(append([]byte(nil), validBlob...), 0x42)
	nanDAO := &planabattle.SkillVisualDAO{
		Name:          strPtr("NaN"),
		VisualDataKey: strPtr("Vis_01"),
		ParticleEffectDatas: []*planabattle.ParticleEffectDAO{
			{Duration: float32(math.NaN())},
		},
	}
	nanBlob, err := memorypack.Serialize(nanDAO)
	require.NoError(t, err)

	for name, blob := range map[string][]byte{
		"truncated":    {0x08, 0x01},
		"trailing":     trailingBlob,
		"null_payload": {0xff},
		"nan_float":    nanBlob,
	} {
		t.Run(name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "SkillVisualEffectDataDBSchema.db")
			createEncryptedDB(t, dbFixtureSpec{
				path: dbPath,
				key:  validKey,
				ddl:  []string{`CREATE TABLE "Common" ("Key" TEXT, "Bytes" BLOB)`},
				inserts: []sqlInsert{
					{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_01", blob}},
				},
			})
			extErr := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
				Extract(context.Background(), dbPath, t.TempDir())
			require.Error(t, extErr)
			assertNoSecretLeak(t, extErr.Error(), validKey)
			assertNoSpoolLeaks(t, spoolTmp)
		})
	}

	t.Run("spool is cleaned up when Save fails", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "SkillVisualEffectDataDBSchema.db")
		createEncryptedDB(t, dbFixtureSpec{
			path: dbPath,
			key:  validKey,
			ddl:  []string{`CREATE TABLE "Common" ("Key" TEXT, "Bytes" BLOB)`},
			inserts: []sqlInsert{
				{`INSERT INTO "Common" VALUES (?, ?)`, []any{"Vis_01", validBlob}},
			},
		})
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("block"), 0o600))

		saveErr := extractor.New(resourceapi.ServerJapan, extractor.WithKey(validKey)).
			Extract(context.Background(), dbPath, blockingFile)
		require.Error(t, saveErr)
		assertNoSecretLeak(t, saveErr.Error(), validKey)
		assertNoSpoolLeaks(t, spoolTmp)
	})
}

func newTestZipCryptoKeys(password []byte) testZipCryptoKeys {
	k := testZipCryptoKeys{0x12345678, 0x23456789, 0x34567890}
	for _, p := range password {
		k.update(p)
	}
	return k
}

func (k *testZipCryptoKeys) update(p byte) {
	k[0] = crc32.IEEETable[(k[0]^uint32(p))&0xff] ^ (k[0] >> 8)
	k[1] += k[0] & 0xff
	k[1] = k[1]*134775813 + 1
	k[2] = crc32.IEEETable[(k[2]^uint32(byte(k[1]>>24)))&0xff] ^ (k[2] >> 8)
}

func (k *testZipCryptoKeys) encryptByte(p byte) byte {
	t := k[2] | 2
	stream := byte(((t * (t ^ 1)) >> 8) & 0xff)
	k.update(p)
	return p ^ stream
}

func writeEncryptedZipFixture(t *testing.T, zipPath string, entries map[string][]byte) {
	t.Helper()
	password := fbsutils.CreateZipPassword(filepath.Base(zipPath))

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
		keys := newTestZipCryptoKeys(password)
		encrypted := make([]byte, 0, 12+compressed.Len())
		header := [12]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, byte(crc >> 24)}
		for _, b := range header {
			encrypted = append(encrypted, keys.encryptByte(b))
		}
		for _, b := range compressed.Bytes() {
			encrypted = append(encrypted, keys.encryptByte(b))
		}

		fh := &zip.FileHeader{
			Name:               name,
			Method:             zip.Deflate,
			Flags:              0x01,
			CRC32:              crc,
			CompressedSize64:   uint64(len(encrypted)),
			UncompressedSize64: uint64(len(plain)),
		}
		rawWriter, err := zw.CreateRaw(fh)
		require.NoError(t, err)
		_, err = rawWriter.Write(encrypted)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0o600))
}

func xorEncryptFlatData(name string, plain []byte) []byte {
	key := fbsutils.CreateKey(name, uint64(len(plain)))
	out := make([]byte, len(plain))
	for i, b := range plain {
		out[i] = b ^ key[i%len(key)]
	}
	return out
}

func japanAdjacentEntries() []adjacentEntry {
	return []adjacentEntry{
		{"characterleveladjustmentexceltable", "characterleveladjustmentexcel"},
		{"interactiveworldraidcarrierexceltable", "interactiveworldraidcarrierexcel"},
		{"localizeetcexceltable", "localizeetcexcel"},
		{"minigamedefensefixedstatexceltable", "minigamedefensefixedstatexcel"},
		{"minigamedreamcollectionscenarioexceltable", "minigamedreamcollectionscenarioexcel"},
		{"productbattlepassexceltable", "productbattlepassexcel"},
		{"scenarioresourceinfoexceltable", "scenarioresourceinfoexcel"},
	}
}

type overlapFixture struct {
	zipPath     string
	dbPath      string
	rawAdjacent map[string][]byte
}

func buildOverlapFixtures(t *testing.T, key []byte) overlapFixture {
	t.Helper()
	fixtureDir := t.TempDir()
	zipPath := filepath.Join(fixtureDir, "Excel.zip")
	dbPath := filepath.Join(fixtureDir, "ExcelDB.db")
	rawAdjacent := buildOverlapZipFixture(t, zipPath)
	buildOverlapDBFixture(t, dbPath, key)
	return overlapFixture{
		zipPath:     zipPath,
		dbPath:      dbPath,
		rawAdjacent: rawAdjacent,
	}
}

func buildOverlapZipFixture(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	emojiTable := &planaflatdata.CharacterDialogEmojiExcelTableDto{
		DataList: []planaflatdata.CharacterDialogEmojiExcelDto{
			{
				GroupID:     1001,
				TargetIndex: 3,
				DialogType:  "Talk",
				Duration:    2500,
				HideUI:      true,
				LocalizeKr:  "emoji_kr",
				LocalizeJp:  "emoji_jp",
			},
		},
	}
	emojiTableBytes, err := emojiTable.Marshal()
	require.NoError(t, err)

	gachaTable := &planaflatdata.GachaSelectPickupGroupExcelTableDto{
		DataList: []planaflatdata.GachaSelectPickupGroupExcelDto{
			{
				ID:           2001,
				NameKr:       "pickup_flatdata_only",
				GachaGroupID: 3001,
				CharacterID:  4001,
			},
		},
	}
	gachaTableBytes, err := gachaTable.Marshal()
	require.NoError(t, err)

	zipEntries := map[string][]byte{
		"characterdialogemojiexceltable.bytes":   xorEncryptFlatData(emojiTable.FlatDataName(), emojiTableBytes),
		"gachaselectpickupgroupexceltable.bytes": xorEncryptFlatData(gachaTable.FlatDataName(), gachaTableBytes),
	}
	adjacent := japanAdjacentEntries()
	rawAdjacent := make(map[string][]byte, len(adjacent))
	for i, entry := range adjacent {
		raw := make([]byte, 8)
		binary.LittleEndian.PutUint64(raw, uint64(0xCAFE0000+i))
		rawAdjacent[entry.zipEntry] = raw
		zipEntries[entry.zipEntry+".bytes"] = raw
	}
	writeEncryptedZipFixture(t, zipPath, zipEntries)
	return rawAdjacent
}

func buildOverlapDBFixture(t *testing.T, dbPath string, key []byte) {
	t.Helper()
	dbEmoji, err := (&planaexcel.CharacterDialogEmojiExcelDto{
		GroupID:     9001,
		TargetIndex: 5,
		DialogType:  "ExcelDBTalk",
		Duration:    4000,
		DurationAdd: 777,
		LocalizeKr:  "exceldb_kr",
		LocalizeJp:  "exceldb_jp",
		CharacterID: 10042,
	}).Marshal()
	require.NoError(t, err)

	dbGacha, err := (&planaexcel.GachaSelectPickupGroupExcelDto{
		ID:           8001,
		GachaGroupID: 8002,
		CharacterID:  8003,
	}).Marshal()
	require.NoError(t, err)

	dbApc, err := (&planaexcel.ApcSlotDefineExcelDto{
		ApcSlotDefineID: 501,
		StatType01:      planaexcel.StatTypeAttackPower,
	}).Marshal()
	require.NoError(t, err)

	createEncryptedDB(t, dbFixtureSpec{
		path: dbPath,
		key:  key,
		ddl: []string{
			`CREATE TABLE "CharacterDialogEmojiDBSchema" ("Bytes" BLOB)`,
			`CREATE TABLE "GachaSelectPickupGroupDBSchema" ("Bytes" BLOB)`,
			`CREATE TABLE "ApcSlotDefineDBSchema" ("Bytes" BLOB)`,
		},
		inserts: []sqlInsert{
			{`INSERT INTO "CharacterDialogEmojiDBSchema" VALUES (?)`, []any{dbEmoji}},
			{`INSERT INTO "GachaSelectPickupGroupDBSchema" VALUES (?)`, []any{dbGacha}},
			{`INSERT INTO "ApcSlotDefineDBSchema" VALUES (?)`, []any{dbApc}},
		},
	})
}

func readFirstJSONRow(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	list, ok := doc["data_list"].([]any)
	require.True(t, ok, "expected data_list array in %s", path)
	require.Len(t, list, 1)
	row, ok := list[0].(map[string]any)
	require.True(t, ok)
	return row
}

func assertOverlapOutputs(t *testing.T, outDir string, rawAdjacent map[string][]byte) {
	t.Helper()
	zipEmoji := readFirstJSONRow(t, filepath.Join(outDir, "Excel", "characterdialogemojiexceltable.json"))
	assert.InDelta(t, float64(1001), zipEmoji["group_id"], 0)
	assert.Equal(t, "emoji_jp", zipEmoji["localize_jp"])
	assert.NotContains(t, zipEmoji, "duration_add")

	dbEmoji := readFirstJSONRow(t, filepath.Join(outDir, "ExcelDB", "CharacterDialogEmojiExcel.json"))
	assert.InDelta(t, float64(9001), dbEmoji["group_id"], 0)
	assert.InDelta(t, float64(777), dbEmoji["duration_add"], 0)
	assert.InDelta(t, float64(10042), dbEmoji["character_id"], 0)

	zipGacha := readFirstJSONRow(t, filepath.Join(outDir, "Excel", "gachaselectpickupgroupexceltable.json"))
	assert.InDelta(t, float64(2001), zipGacha["id"], 0)
	assert.Equal(t, "pickup_flatdata_only", zipGacha["name_kr"])

	dbGacha := readFirstJSONRow(t, filepath.Join(outDir, "ExcelDB", "GachaSelectPickupGroupExcel.json"))
	assert.InDelta(t, float64(8001), dbGacha["id"], 0)
	assert.NotContains(t, dbGacha, "name_kr")

	apcRow := readFirstJSONRow(t, filepath.Join(outDir, "ExcelDB", "ApcSlotDefineExcel.json"))
	assert.InDelta(t, float64(2), apcRow["stat_type01"], 0)

	for _, entry := range japanAdjacentEntries() {
		got, err := os.ReadFile(filepath.Join(outDir, "Excel", entry.zipEntry+".json"))
		require.NoError(t, err)
		assert.Equal(t, rawAdjacent[entry.zipEntry], got, "adjacent entry %s must remain raw bytes", entry.zipEntry)
	}
}

func TestJapanSameNamedTableOverlapAndAdjacentEntries(t *testing.T) {
	require.NotNil(t, planaflatdata.GetFlatDataByName("characterdialogemojiexceltable"))
	require.NotNil(t, planaexcel.GetFlatDataByName("characterdialogemojiexcel"))
	require.NotNil(t, planaflatdata.GetFlatDataByName("gachaselectpickupgroupexceltable"))
	require.NotNil(t, planaexcel.GetFlatDataByName("gachaselectpickupgroupexcel"))

	for _, entry := range japanAdjacentEntries() {
		assert.Nil(t, planaflatdata.GetFlatDataByName(entry.zipEntry))
		assert.Nil(t, planaflatdata.GetFlatDataByName(entry.excelName))
		assert.NotNil(t, planaexcel.GetFlatDataByName(entry.excelName))
	}

	key := randomKey(t)
	fix := buildOverlapFixtures(t, key)
	zipPath, dbPath, rawAdjacent := fix.zipPath, fix.dbPath, fix.rawAdjacent

	orders := []struct {
		name  string
		paths []string
	}{
		{name: "zip_then_db", paths: []string{zipPath, dbPath}},
		{name: "db_then_zip", paths: []string{dbPath, zipPath}},
	}
	for _, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			outDir := t.TempDir()
			client := extractor.New(resourceapi.ServerJapan, extractor.WithKey(key))
			for _, p := range order.paths {
				require.NoError(t, client.Extract(context.Background(), p, outDir))
			}
			assertOverlapOutputs(t, outDir, rawAdjacent)
		})
	}
}

func TestBattleAndExcelDBUppercaseExtensionParity(t *testing.T) {
	t.Parallel()

	key := randomKey(t)
	tc := regionTestCase{
		name:         "japan",
		server:       resourceapi.ServerJapan,
		encodeLogic:  encodeJapanLogicEffect,
		encodeSkill:  encodeJapanSkillLogic,
		encodeVisual: encodeJapanSkillVisual,
	}
	srcDir := populateRegionBattleFixtures(t, tc, key)[0]
	buildOverlapDBFixture(t, filepath.Join(srcDir, "ExcelDB.db"), key)

	dbStems := []string{
		"ExcelDB",
		"LevelSkillDataDBSchema",
		"LogicEffectDataDBSchema",
		"SkillVisualEffectDataDBSchema",
	}
	client := extractor.New(resourceapi.ServerJapan, extractor.WithKey(key))

	for _, stem := range dbStems {
		t.Run(stem, func(t *testing.T) {
			t.Parallel()
			payload, err := os.ReadFile(filepath.Join(srcDir, stem+".db"))
			require.NoError(t, err)

			lowerIn := filepath.Join(t.TempDir(), stem+".db")
			upperIn := filepath.Join(t.TempDir(), stem+".DB")
			require.NoError(t, os.WriteFile(lowerIn, payload, 0o600))
			require.NoError(t, os.WriteFile(upperIn, payload, 0o600))

			lowerOut := t.TempDir()
			upperOut := t.TempDir()
			require.NoError(t, client.Extract(context.Background(), lowerIn, lowerOut))
			require.NoError(t, client.Extract(context.Background(), upperIn, upperOut))

			lowerHashes := hashDirectoryFiles(t, lowerOut)
			upperHashes := hashDirectoryFiles(t, upperOut)
			require.NotEmpty(t, lowerHashes)
			assert.Equal(t, lowerHashes, upperHashes)
		})
	}
}

type specialPathRegionCase struct {
	name        string
	server      resourceapi.Server
	encodeLogic func(*testing.T, string, int32, int64) []byte
}

func TestBattleExtractionSpecialPathsReadOnlyAndCancel(t *testing.T) {
	spoolTmp := setTestTempDir(t)

	regions := []specialPathRegionCase{
		{name: "japan", server: resourceapi.ServerJapan, encodeLogic: encodeJapanLogicEffect},
		{name: "global", server: resourceapi.ServerGlobal, encodeLogic: encodeGlobalLogicEffect},
	}

	dirNames := []string{
		"battle dir #1 %25 % 日本語",
	}
	if runtime.GOOS != "windows" {
		dirNames = append(dirNames, `back\slash #1 %25 日本語`)
	}

	for _, region := range regions {
		for _, dirName := range dirNames {
			t.Run(region.name+"/"+dirName, func(t *testing.T) {
				runBattleSpecialPathCase(t, region, dirName, spoolTmp)
			})
		}
	}
}

func runBattleSpecialPathCase(t *testing.T, region specialPathRegionCase, dirName, spoolTmp string) {
	t.Helper()

	ctx := context.Background()
	key := randomKey(t)
	specialDir := filepath.Join(t.TempDir(), dirName)
	require.NoError(t, os.MkdirAll(specialDir, 0o755))

	dbPath := filepath.Join(specialDir, "LogicEffectDataDBSchema.db")
	blob := region.encodeLogic(t, "Special_Group_01", 3, 77)
	createEncryptedDB(t, dbFixtureSpec{
		path: dbPath,
		key:  key,
		ddl:  []string{`CREATE TABLE "LogicEffect_PC" ("GroupId" TEXT, "Level" INTEGER, "Bytes" BLOB)`},
		inserts: []sqlInsert{
			{`INSERT INTO "LogicEffect_PC" VALUES (?, ?, ?)`, []any{"Special_Group_01", 3, blob}},
		},
	})

	info, err := os.Stat(dbPath)
	require.NoError(t, err)
	assert.False(t, info.IsDir())
	assert.Positive(t, info.Size())

	origBytes, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	dirEntries, err := os.ReadDir(specialDir)
	require.NoError(t, err)
	require.Len(t, dirEntries, 1)
	assert.Equal(t, "LogicEffectDataDBSchema.db", dirEntries[0].Name())

	require.NoError(t, os.Chmod(dbPath, 0o400))
	t.Cleanup(func() {
		_ = os.Chmod(dbPath, 0o600)
	})

	outDir := t.TempDir()
	client := extractor.New(region.server, extractor.WithKey(key))
	require.NoError(t, client.Extract(ctx, dbPath, outDir))

	gotBytes, err := os.ReadFile(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_PC.json"))
	require.NoError(t, err)
	var doc logicEffectDoc
	require.NoError(t, json.Unmarshal(gotBytes, &doc))
	require.Len(t, doc.DataList, 1)
	assert.Equal(t, "Special_Group_01", doc.DataList[0].GroupID)
	assert.Equal(t, int32(3), doc.DataList[0].Level)
	assert.InDelta(t, float64(77), doc.DataList[0].Data["LimitAmount"], 0)

	afterBytes, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	assert.Equal(t, origBytes, afterBytes)

	assertBattleSpecialPathErrors(t, region.server, dbPath, key)
	assertNoSpoolLeaks(t, spoolTmp)
}

func assertBattleSpecialPathErrors(t *testing.T, server resourceapi.Server, dbPath string, key []byte) {
	t.Helper()
	ctx := context.Background()

	missingPath := filepath.Join(filepath.Dir(dbPath), "LevelSkillDataDBSchema.db")
	err := extractor.New(server, extractor.WithKey(key)).Extract(ctx, missingPath, t.TempDir())
	require.ErrorIs(t, err, os.ErrNotExist)
	_, statErr := os.Stat(missingPath)
	require.ErrorIs(t, statErr, os.ErrNotExist)

	wrongKey := randomKey(t)
	err = extractor.New(server, extractor.WithKey(wrongKey)).Extract(ctx, dbPath, t.TempDir())
	require.ErrorIs(t, err, extractor.ErrBattleDBVerifyFailed)
	assertNoSecretLeak(t, err.Error(), wrongKey)
	assertNoSecretLeak(t, err.Error(), key)
	assert.NotContains(t, err.Error(), "mode=ro")

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	err = extractor.New(server, extractor.WithKey(key)).Extract(canceledCtx, dbPath, t.TempDir())
	require.ErrorIs(t, err, context.Canceled)
	assertNoSecretLeak(t, err.Error(), key)
	assert.NotContains(t, err.Error(), "mode=ro")
}
