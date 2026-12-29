package atomicfile_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
)

type failingReader struct {
	prefix []byte
	err    error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.prefix) > 0 {
		n := copy(p, f.prefix)
		f.prefix = f.prefix[n:]
		return n, nil
	}
	return 0, f.err
}

func TestValidatePaths(t *testing.T) {
	t.Parallel()

	t.Run("valid relative paths", func(t *testing.T) {
		t.Parallel()
		for _, p := range []string{"file.json", "a/b/c.bin", "dir/.hidden"} {
			got, err := atomicfile.ValidateRelativePath(p)
			require.NoError(t, err, "path=%q", p)
			assert.Equal(t, p, got)
		}
	})

	t.Run("unsafe relative paths", func(t *testing.T) {
		t.Parallel()
		bad := []string{
			"",
			"/abs/path",
			"trailing/",
			"../escape",
			"a/../b",
			"a/./b",
			".",
			"..",
			"a//b",
			`a\b`,
			"a\x00b",
			"C:foo.txt",
			"C:/foo.txt",
		}
		for _, p := range bad {
			_, err := atomicfile.ValidateRelativePath(p)
			require.ErrorIs(t, err, atomicfile.ErrUnsafePath, "path=%q", p)
		}
	})

	t.Run("single component", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, atomicfile.ValidateSingleComponent("Excel.zip"))
		require.ErrorIs(t, atomicfile.ValidateSingleComponent("sub/Excel.zip"), atomicfile.ErrUnsafePath)
		require.ErrorIs(t, atomicfile.ValidateSingleComponent(".."), atomicfile.ErrUnsafePath)
	})

	t.Run("extension validation", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, atomicfile.ValidateExtension(".json"))
		require.NoError(t, atomicfile.ValidateExtension(".bytes"))
		for _, bad := range []string{"", ".", "json", "./json", "../json", `.a\b`, ".a\x00b"} {
			require.ErrorIs(t, atomicfile.ValidateExtension(bad), atomicfile.ErrUnsafePath, "ext=%q", bad)
		}
	})
}

func TestWriteReaderAtomicAndCleanup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root, err := atomicfile.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()

	// Initial write into nested directory.
	n, err := atomicfile.WriteReader(root, "sub/dir/data.json", strings.NewReader(`{"v":1}`))
	require.NoError(t, err)
	assert.Equal(t, int64(7), n)

	got, err := os.ReadFile(filepath.Join(dir, "sub", "dir", "data.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"v":1}`, string(got))

	// Failed mid-stream write must preserve original file and leave zero temp files.
	readSentinel := errors.New("stream broken")
	_, err = atomicfile.WriteReader(root, "sub/dir/data.json", &failingReader{
		prefix: []byte(`{"partial"`),
		err:    readSentinel,
	})
	require.ErrorIs(t, err, readSentinel)

	got, err = os.ReadFile(filepath.Join(dir, "sub", "dir", "data.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"v":1}`, string(got))

	entries, err := os.ReadDir(filepath.Join(dir, "sub", "dir"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "data.json", entries[0].Name())

	// Successful overwrite replaces target cleanly.
	require.NoError(t, atomicfile.WriteBytes(root, "sub/dir/data.json", []byte(`{"v":2}`)))
	got, err = os.ReadFile(filepath.Join(dir, "sub", "dir", "data.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"v":2}`, string(got))
}

func TestPendingLifecycleAndValidationBeforeCommit(t *testing.T) {
	t.Parallel()

	t.Run("abort leaves original intact and removes temp", func(t *testing.T) {
		t.Parallel()
		subDir := t.TempDir()
		subRoot, openErr := atomicfile.OpenRoot(subDir)
		require.NoError(t, openErr)
		defer subRoot.Close()

		require.NoError(t, atomicfile.WriteBytes(subRoot, "out.bin", []byte("original")))

		p, createErr := atomicfile.Create(subRoot, "out.bin")
		require.NoError(t, createErr)
		_, writeErr := p.File().Write([]byte("staged-bad"))
		require.NoError(t, writeErr)
		require.NoError(t, p.Close())

		// Reopen staged file for validation before deciding to abort.
		f, reopenErr := subRoot.Open(p.TempRelPath())
		require.NoError(t, reopenErr)
		staged, readErr := io.ReadAll(f)
		require.NoError(t, readErr)
		require.NoError(t, f.Close())
		assert.Equal(t, "staged-bad", string(staged))

		require.NoError(t, p.Abort())
		require.NoError(t, p.Abort()) // idempotent
		require.Error(t, p.Commit())  // cannot commit after abort

		got, readOrigErr := os.ReadFile(filepath.Join(subDir, "out.bin"))
		require.NoError(t, readOrigErr)
		assert.Equal(t, "original", string(got))

		entries, dirErr := os.ReadDir(subDir)
		require.NoError(t, dirErr)
		assert.Len(t, entries, 1)
	})

	t.Run("close validate commit replaces target and abort becomes no-op", func(t *testing.T) {
		t.Parallel()
		subDir := t.TempDir()
		subRoot, openErr := atomicfile.OpenRoot(subDir)
		require.NoError(t, openErr)
		defer subRoot.Close()

		p, createErr := atomicfile.Create(subRoot, "out.bin")
		require.NoError(t, createErr)
		assert.Equal(t, "out.bin", p.TargetRelPath())
		_, writeErr := p.File().Write([]byte("validated"))
		require.NoError(t, writeErr)
		require.NoError(t, p.Close())
		require.NoError(t, p.Commit())
		require.NoError(t, p.Abort()) // no-op after commit

		got, readErr := os.ReadFile(filepath.Join(subDir, "out.bin"))
		require.NoError(t, readErr)
		assert.Equal(t, "validated", string(got))
	})

	t.Run("rejects existing directory target", func(t *testing.T) {
		t.Parallel()
		subDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(subDir, "existing-dir"), atomicfile.DirPerm))
		subRoot, openErr := atomicfile.OpenRoot(subDir)
		require.NoError(t, openErr)
		defer subRoot.Close()

		_, createErr := atomicfile.Create(subRoot, "existing-dir")
		require.ErrorIs(t, createErr, atomicfile.ErrTargetIsDirectory)
	})
}

func TestOpenSubRootWriteFileAndSymlinkContainment(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	outsideDir := t.TempDir()

	root, err := atomicfile.OpenRoot(baseDir)
	require.NoError(t, err)
	defer root.Close()

	sub, err := atomicfile.OpenSubRoot(root, "Excel")
	require.NoError(t, err)
	defer sub.Close()
	require.NoError(t, atomicfile.WriteBytes(sub, "a.json", []byte("{}")))

	got, err := os.ReadFile(filepath.Join(baseDir, "Excel", "a.json"))
	require.NoError(t, err)
	assert.Equal(t, "{}", string(got))

	// WriteFile helper writes atomically to an arbitrary target path.
	target := filepath.Join(baseDir, "nested", "catalog.bytes")
	n, err := atomicfile.WriteFile(target, bytes.NewReader([]byte{1, 2, 3, 4}))
	require.NoError(t, err)
	assert.Equal(t, int64(4), n)
	gotBytes, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2, 3, 4}, gotBytes)

	// WriteFile rejects trailing-slash and existing-directory targets without creating files inside.
	existingDir := filepath.Join(baseDir, "existing-target-dir")
	require.NoError(t, os.Mkdir(existingDir, atomicfile.DirPerm))
	_, err = atomicfile.WriteFile(existingDir+"/", bytes.NewReader([]byte("nope")))
	require.ErrorIs(t, err, atomicfile.ErrTargetIsDirectory)
	_, err = atomicfile.WriteFile(existingDir, bytes.NewReader([]byte("nope")))
	require.ErrorIs(t, err, atomicfile.ErrTargetIsDirectory)
	entries, err := os.ReadDir(existingDir)
	require.NoError(t, err)
	assert.Empty(t, entries)

	// Non-existent path ending in a slash is also rejected without creating the directory.
	missingDirSlash := filepath.Join(baseDir, "never-created") + "/"
	_, err = atomicfile.WriteFile(missingDirSlash, bytes.NewReader([]byte("nope")))
	require.ErrorIs(t, err, atomicfile.ErrTargetIsDirectory)
	_, statMissingErr := os.Stat(filepath.Join(baseDir, "never-created"))
	require.ErrorIs(t, statMissingErr, os.ErrNotExist)

	// Symlink inside root pointing outside must be rejected by os.Root.
	require.NoError(t, os.Symlink(outsideDir, filepath.Join(baseDir, "escape")))
	err = atomicfile.WriteBytes(root, "escape/pwn.txt", []byte("nope"))
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(outsideDir, "pwn.txt"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestCollisionTracker(t *testing.T) {
	t.Parallel()

	tracker := atomicfile.NewCollisionTracker(4)
	require.NoError(t, tracker.Add("a/Foo.json", "a/Foo.bytes"))
	require.NoError(t, tracker.Add("a/Bar.json", "a/Bar.bytes"))

	err := tracker.Add("a/foo.json", "a/foo.bytes")
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)
	assert.Contains(t, err.Error(), "a/Foo.bytes")
	assert.Contains(t, err.Error(), "a/foo.bytes")

	// Unicode case-fold collisions (matching strings.EqualFold).
	require.NoError(t, tracker.Add("Σ.json", "sigma-upper"))
	err = tracker.Add("ς.json", "sigma-final")
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)
	err = tracker.Add("σ.json", "sigma-lower")
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)

	require.NoError(t, tracker.Add("S.json", "ascii-s"))
	err = tracker.Add("ſ.json", "long-s")
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)

	require.NoError(t, tracker.Add("K.json", "ascii-k"))
	err = tracker.Add("K.json", "kelvin-sign")
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)

	// Distinct Unicode names remain allowed.
	require.NoError(t, tracker.Add("Ω.json", "omega"))
}
