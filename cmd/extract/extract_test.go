package extract_test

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
	"strings"
	"testing"

	_ "github.com/mutecomm/go-sqlcipher/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	memorypack "github.com/arisu-archive/memorypack-go/v2"
	planabattle "github.com/arisu-archive/plana-dao/battle"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"

	"github.com/arisu-archive/assets-dumper/cmd/extract"
	"github.com/arisu-archive/assets-dumper/cmd/root"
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

	q := url.Values{}
	q.Set("_pragma_key", fmt.Sprintf("x'%x'", key))
	q.Set("_pragma_cipher_page_size", "4096")
	dsn := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: q.Encode()}).String()

	db, err := sql.Open("sqlite3", dsn)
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

func TestExtractCommandHappyPaths(t *testing.T) {
	spoolTmp := t.TempDir()
	t.Setenv("TMPDIR", spoolTmp)

	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	t.Run("extracts battle DB via --key-stdin", func(t *testing.T) {
		outDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		cmd := extract.NewCommand().Command()
		cmd.SetIn(strings.NewReader(keyB64 + "\n"))
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"-s", "japan", "-i", dbPath, "-o", outDir, "--key-stdin"})

		require.NoError(t, cmd.ExecuteContext(context.Background()))
		assertNoKeyMaterial(t, stdout.String()+stderr.String(), key)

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
		cmd := extract.NewCommand().Command()
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"-s", "japan", "-i", dbPath, "-o", outDir, "-k", keyB64})

		require.NoError(t, cmd.ExecuteContext(context.Background()))
		assertNoKeyMaterial(t, stdout.String()+stderr.String(), key)

		_, err := os.Stat(filepath.Join(outDir, "LogicEffectDataDBSchema", "LogicEffect_PC.json"))
		require.NoError(t, err)
	})
}

func TestExtractCommandRejectsConflictingAndInvalidKeys(t *testing.T) {
	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	t.Run("rejects -k and --key-stdin together", func(t *testing.T) {
		for _, args := range [][]string{
			{"-s", "japan", "-i", dbPath, "-o", t.TempDir(), "-k", keyB64, "--key-stdin"},
			{"-s", "japan", "-i", dbPath, "-o", t.TempDir(), "-k", "", "--key-stdin"},
		} {
			var stdout, stderr bytes.Buffer
			cmd := extract.NewCommand().Command()
			cmd.SetIn(strings.NewReader(keyB64 + "\n"))
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(args)

			err := cmd.ExecuteContext(context.Background())
			require.ErrorIs(t, err, extract.ErrConflictingKeyFlags)
			assertNoKeyMaterial(t, err.Error()+stdout.String()+stderr.String(), key)
		}
	})

	t.Run("rejects invalid --key-stdin payloads without leaking input", func(t *testing.T) {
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
				var stdout, stderr bytes.Buffer
				cmd := extract.NewCommand().Command()
				cmd.SetIn(strings.NewReader(tc.stdin))
				cmd.SetOut(&stdout)
				cmd.SetErr(&stderr)
				cmd.SetArgs([]string{"-s", "japan", "-i", dbPath, "-o", t.TempDir(), "--key-stdin"})

				err := cmd.ExecuteContext(context.Background())
				require.ErrorIs(t, err, extract.ErrInvalidKey)
				combined := err.Error() + stdout.String() + stderr.String()
				assertNoKeyMaterial(t, combined, key)
				assert.NotContains(t, combined, secretGarbage)
			})
		}
	})
}

func TestExtractRootCommandWrapperNoSecretOrSpoolLeak(t *testing.T) {
	spoolTmp := t.TempDir()
	t.Setenv("TMPDIR", spoolTmp)

	key := testRandomKey(t)
	wrongKey := testRandomKey(t)
	wrongKeyB64 := base64.StdEncoding.EncodeToString(wrongKey)
	dbPath := filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db")
	buildLogicEffectFixtureDB(t, dbPath, key)

	var stdout, stderr bytes.Buffer
	exitCode := 0
	root.Execute(root.ExecuteConfig{
		Version: "test",
		Exit:    func(code int) { exitCode = code },
		In:      strings.NewReader(wrongKeyB64 + "\n"),
		Out:     &stdout,
		Err:     &stderr,
		Args:    []string{"-v", "x", "-s", "japan", "-i", dbPath, "-o", t.TempDir(), "--key-stdin"},
	})

	assert.Equal(t, 1, exitCode)
	assertNoKeyMaterial(t, stdout.String()+stderr.String(), key, wrongKey)

	entries, err := os.ReadDir(spoolTmp)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), "assets-dumper-battle-"))
	}
}
