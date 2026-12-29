package cli_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/packer"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	_ "github.com/mutecomm/go-sqlcipher/v4"

	aronaexcel "github.com/arisu-archive/arona-flatbuffers/go/excel"
	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	planaflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

func buildPackZipFixture(t *testing.T, zipPath string) {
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
	emojiWire, err := emojiTable.Marshal()
	require.NoError(t, err)
	emojiPlain := table.EncryptFlatDataBytes(emojiTable, emojiWire)

	constTable := &planaflatdata.ConstCommonExcelTableDto{
		DataList: []planaflatdata.ConstCommonExcelDto{
			{AccountMaxLevel: 90, CafeCameraDragThreshold: -135000000},
		},
	}
	constTable.InitKey([]byte{})
	constWire, err := constTable.Marshal()
	require.NoError(t, err)
	constPlain := table.EncryptFlatDataBytes(constTable, constWire)

	password := fbsutils.CreateZipPassword(filepath.Base(zipPath))
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name:   "characterdialogemojiexceltable.bytes",
		Method: zip.Deflate,
	}, emojiPlain, password))
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name:   "constcommonexceltable.bytes",
		Method: zip.Deflate,
	}, constPlain, password))
	require.NoError(t, archive.WriteEncryptedEntry(zw, zip.FileHeader{
		Name:   "rawcipher.json",
		Method: zip.Deflate,
	}, []byte{0xde, 0xad, 0xbe, 0xef}, password))
	require.NoError(t, zw.Close())
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0o600))
}

func buildPackExcelDBFixture(t *testing.T, dbPath string, key []byte) {
	t.Helper()
	row1 := &aronaexcel.AcademyLocationExcelDto{
		ID:              101,
		LocalizeEtcID:   201,
		PrefabPath:      "Prefabs/GlobalOrig",
		OpenTeacherRank: 3,
	}
	blob1, err := row1.Marshal()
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

	_, err = db.Exec(`CREATE TABLE "AcademyLocationDBSchema" ("Id" INTEGER PRIMARY KEY, "Bytes" BLOB)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO "AcademyLocationDBSchema" VALUES (?, ?)`, int64(101), blob1)
	require.NoError(t, err)
}

type packZipFixture struct {
	baseZip           string
	extractedExcelDir string
}

func extractBaseZipForPackTest(t *testing.T) packZipFixture {
	t.Helper()
	baseZip := filepath.Join(t.TempDir(), "Excel.zip")
	buildPackZipFixture(t, baseZip)

	extractedDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	extractCmd := cli.NewRootCommand(cli.Config{Out: &stdout, Err: &stderr})
	extractCmd.SetArgs([]string{"x", "-s", "jp", "-i", baseZip, "-o", extractedDir})
	require.NoError(t, extractCmd.ExecuteContext(context.Background()))
	return packZipFixture{
		baseZip:           baseZip,
		extractedExcelDir: filepath.Join(extractedDir, "Excel"),
	}
}

func TestPackCommandEncryptedZipRoundTrip(t *testing.T) {
	t.Parallel()

	fix := extractBaseZipForPackTest(t)
	baseZip, inputDir := fix.baseZip, fix.extractedExcelDir
	workInput := filepath.Join(t.TempDir(), "edited")
	require.NoError(t, os.MkdirAll(workInput, 0o755))

	emojiJSONPath := filepath.Join(inputDir, "characterdialogemojiexceltable.json")
	emojiData, err := os.ReadFile(emojiJSONPath)
	require.NoError(t, err)
	edited := strings.Replace(string(emojiData), "emoji_jp", "modded_jp", 1)
	require.NotEqual(t, string(emojiData), edited)
	require.NoError(t, os.WriteFile(
		filepath.Join(workInput, "characterdialogemojiexceltable.json"),
		[]byte(edited),
		0o600,
	))

	outZip := filepath.Join(t.TempDir(), "Excel.zip")
	var stdout, stderr bytes.Buffer
	packCmd := cli.NewRootCommand(cli.Config{Out: &stdout, Err: &stderr})
	packCmd.SetArgs([]string{
		"-v", "pack", "-s", "jp", "-b", baseZip, "-i", workInput, "-o", outZip, "--json",
	})
	require.NoError(t, packCmd.ExecuteContext(context.Background()))
	assert.Contains(t, stderr.String(), "verbose mode enabled")

	var res packer.Result
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &res))
	assert.Equal(t, outZip, res.OutputPath)
	assert.Equal(t, []string{"characterdialogemojiexceltable.bytes"}, res.Modified)
	assert.Equal(t, 2, res.Unchanged)
	assert.Positive(t, res.Size)
	assert.Len(t, res.CRC32Hex, 8)
	assert.Len(t, res.MD5, 32)

	verifyDir := t.TempDir()
	var verifyOut, verifyErr bytes.Buffer
	verifyCmd := cli.NewRootCommand(cli.Config{Out: &verifyOut, Err: &verifyErr})
	verifyCmd.SetArgs([]string{"x", "-s", "jp", "-i", outZip, "-o", verifyDir})
	require.NoError(t, verifyCmd.ExecuteContext(context.Background()))

	gotEmoji, err := os.ReadFile(filepath.Join(verifyDir, "Excel", "characterdialogemojiexceltable.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotEmoji), "modded_jp")

	gotRaw, err := os.ReadFile(filepath.Join(verifyDir, "Excel", "rawcipher.json"))
	require.NoError(t, err)
	assert.Equal(t, []byte{0xde, 0xad, 0xbe, 0xef}, gotRaw)
}

func TestPackCommandRejectsUnsafeNegativeFloatEdit(t *testing.T) {
	t.Parallel()

	fix := extractBaseZipForPackTest(t)
	baseZip, inputDir := fix.baseZip, fix.extractedExcelDir
	baseBytesBefore, err := os.ReadFile(baseZip)
	require.NoError(t, err)

	workInput := filepath.Join(t.TempDir(), "unsafe")
	require.NoError(t, os.MkdirAll(workInput, 0o755))

	constData, err := os.ReadFile(filepath.Join(inputDir, "constcommonexceltable.json"))
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(constData, &doc))
	list, ok := doc["data_list"].([]any)
	require.True(t, ok)
	require.Len(t, list, 1)
	row, ok := list[0].(map[string]any)
	require.True(t, ok)
	row["AccountMaxLevel"] = 99
	edited, err := json.Marshal(doc)
	require.NoError(t, err)
	require.NotEqual(t, string(constData), string(edited))

	require.NoError(t, os.WriteFile(
		filepath.Join(workInput, "constcommonexceltable.json"),
		edited,
		0o600,
	))

	outZip := filepath.Join(t.TempDir(), "Excel.zip")
	var stdout, stderr bytes.Buffer
	packCmd := cli.NewRootCommand(cli.Config{Out: &stdout, Err: &stderr})
	packCmd.SetArgs([]string{"p", "-s", "jp", "-b", baseZip, "-i", workInput, "-o", outZip})

	packErr := packCmd.ExecuteContext(context.Background())
	require.ErrorIs(t, packErr, packer.ErrRoundTripMismatch)
	assert.Contains(t, packErr.Error(), "cafe_camera_drag_threshold")

	_, statErr := os.Stat(outZip)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	baseBytesAfter, err := os.ReadFile(baseZip)
	require.NoError(t, err)
	assert.Equal(t, baseBytesBefore, baseBytesAfter)
}

func TestPackCommandExcelDBWithKeyStdinAndPlainSummary(t *testing.T) {
	t.Parallel()

	key := testRandomKey(t)
	keyB64 := base64.StdEncoding.EncodeToString(key)

	baseDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	buildPackExcelDBFixture(t, baseDB, key)

	extractedDir := t.TempDir()
	extractCmd := cli.NewRootCommand(cli.Config{In: strings.NewReader(keyB64 + "\n")})
	extractCmd.SetArgs([]string{"x", "-s", "gl", "-i", baseDB, "-o", extractedDir, "--key-stdin"})
	require.NoError(t, extractCmd.ExecuteContext(context.Background()))

	tableJSONPath := filepath.Join(extractedDir, "ExcelDB", "AcademyLocationExcel.json")
	origJSON, err := os.ReadFile(tableJSONPath)
	require.NoError(t, err)
	editedJSON := strings.Replace(string(origJSON), "Prefabs/GlobalOrig", "Prefabs/GlobalMod", 1)
	require.NotEqual(t, string(origJSON), editedJSON)

	editedPath := filepath.Join(t.TempDir(), "AcademyLocationExcel.json")
	require.NoError(t, os.WriteFile(editedPath, []byte(editedJSON), 0o600))

	outDB := filepath.Join(t.TempDir(), "ExcelDB.db")
	var stdout, stderr bytes.Buffer
	packCmd := cli.NewRootCommand(cli.Config{
		In:  strings.NewReader(keyB64 + "\n"),
		Out: &stdout,
		Err: &stderr,
	})
	packCmd.SetArgs([]string{
		"-v", "pack", "-s", "gl", "-b", baseDB, "-i", editedPath, "-o", outDB, "--key-stdin",
	})
	require.NoError(t, packCmd.ExecuteContext(context.Background()))

	assertNoKeyMaterial(t, stdout.String()+stderr.String(), key)
	assert.Contains(t, stdout.String(), "Output:")
	assert.Contains(t, stdout.String(), "AcademyLocation")
	assert.Contains(t, stdout.String(), "CRC32:")
	assert.Contains(t, stdout.String(), "MD5:")

	verifyDir := t.TempDir()
	verifyCmd := cli.NewRootCommand(cli.Config{In: strings.NewReader(keyB64 + "\n")})
	verifyCmd.SetArgs([]string{"x", "-s", "gl", "-i", outDB, "-o", verifyDir, "--key-stdin"})
	require.NoError(t, verifyCmd.ExecuteContext(context.Background()))

	gotJSON, err := os.ReadFile(filepath.Join(verifyDir, "ExcelDB", "AcademyLocationExcel.json"))
	require.NoError(t, err)
	assert.Contains(t, string(gotJSON), "Prefabs/GlobalMod")
}

func TestPackCommandFlagValidationAndDI(t *testing.T) {
	t.Parallel()

	t.Run("rejects conflicting -k and --key-stdin without calling Pack", func(t *testing.T) {
		t.Parallel()
		called := false
		key := testRandomKey(t)
		keyB64 := base64.StdEncoding.EncodeToString(key)

		cmd := cli.NewRootCommand(cli.Config{
			In: strings.NewReader(keyB64 + "\n"),
			Pack: func(context.Context, packer.Request) (packer.Result, error) {
				called = true
				return packer.Result{}, nil
			},
		})
		cmd.SetArgs([]string{
			"pack", "-s", "jp", "-b", "base.db", "-i", "in", "-o", "out.db",
			"-k", keyB64, "--key-stdin",
		})

		err := cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, cli.ErrConflictingKeyFlags)
		assert.False(t, called)
		assertNoKeyMaterial(t, err.Error(), key)
	})

	t.Run("rejects invalid server and forwards clean Request via DI", func(t *testing.T) {
		t.Parallel()
		cmdBad := cli.NewRootCommand(cli.Config{})
		cmdBad.SetArgs([]string{"pack", "-s", "bogus", "-b", "a.zip", "-i", "in", "-o", "out/a.zip"})
		require.ErrorIs(t, cmdBad.ExecuteContext(context.Background()), cli.ErrInvalidServer)

		var gotReq packer.Request
		var stdout bytes.Buffer
		cmd := cli.NewRootCommand(cli.Config{
			Out: &stdout,
			Pack: func(_ context.Context, req packer.Request) (packer.Result, error) {
				gotReq = req
				return packer.Result{
					OutputPath: req.OutputPath,
					Modified:   nil,
					Unchanged:  5,
					Size:       128,
					CRC32:      0x01020304,
					CRC32Hex:   "01020304",
					MD5:        "0123456789abcdef0123456789abcdef",
				}, nil
			},
		})
		cmd.SetArgs([]string{
			"pack", "-s", "gl", "-b", "base/Excel.zip", "-i", "edited", "-o", "out/Excel.zip", "--json",
		})
		require.NoError(t, cmd.ExecuteContext(context.Background()))
		assert.Equal(t, resourceapi.ServerGlobal, gotReq.Server)
		assert.Equal(t, "base/Excel.zip", gotReq.BasePath)
		assert.Equal(t, "edited", gotReq.InputPath)
		assert.Equal(t, "out/Excel.zip", gotReq.OutputPath)

		var res packer.Result
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &res))
		assert.NotNil(t, res.Modified)
		assert.Empty(t, res.Modified)
		assert.Equal(t, 5, res.Unchanged)
	})
}

func TestPackCommandKeyStdinRespectsContextCancel(t *testing.T) {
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
		Pack: func(context.Context, packer.Request) (packer.Result, error) {
			t.Fatal("Pack must not be called when stdin reading is canceled")
			return packer.Result{}, nil
		},
	})
	cmd.SetArgs([]string{
		"pack", "-s", "jp", "-b", "base.db", "-i", "edited", "-o", "out.db", "--key-stdin",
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
		t.Fatal("pack --key-stdin remained blocked after context cancellation")
	}
}
