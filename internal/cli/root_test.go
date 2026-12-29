package cli_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/cli"
	"github.com/arisu-archive/assets-dumper/pkg/downloader"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type fakeClient struct {
	server           resourceapi.Server
	latestVersion    string
	latestVersionErr error
	release          resourceapi.Release
	resolveErr       error

	mu            sync.Mutex
	latestCalls   int
	resolveCalls  int
	resolvedQueue []resourceapi.Target
}

func (f *fakeClient) Server() resourceapi.Server {
	return f.server
}

func (f *fakeClient) LatestVersion(context.Context) (string, error) {
	f.mu.Lock()
	f.latestCalls++
	f.mu.Unlock()
	if f.latestVersionErr != nil {
		return "", f.latestVersionErr
	}
	return f.latestVersion, nil
}

func (f *fakeClient) Resolve(_ context.Context, target resourceapi.Target) (resourceapi.Release, error) {
	f.mu.Lock()
	f.resolveCalls++
	f.resolvedQueue = append(f.resolvedQueue, target)
	f.mu.Unlock()
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return f.release, nil
}

type fakeRelease struct {
	server        resourceapi.Server
	version       string
	patchVersion  string
	catalogs      map[resourceapi.CatalogType]resourceapi.Catalog
	catalogErrs   map[resourceapi.CatalogType]error
	resources     []resourceapi.Resource
	listErr       error
	payloads      map[string][]byte
	downloadErrs  map[string]error
	downloadHook  func(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error)
	listFilter    string
	catalogCalls  []resourceapi.CatalogType
	downloadCalls []string
	mu            sync.Mutex
}

func (r *fakeRelease) Server() resourceapi.Server { return r.server }
func (r *fakeRelease) Version() string            { return r.version }
func (r *fakeRelease) PatchVersion() string       { return r.patchVersion }

func (r *fakeRelease) GetCatalog(_ context.Context, catalogType resourceapi.CatalogType) (resourceapi.Catalog, error) {
	r.mu.Lock()
	r.catalogCalls = append(r.catalogCalls, catalogType)
	r.mu.Unlock()
	if err := r.catalogErrs[catalogType]; err != nil {
		return resourceapi.Catalog{}, err
	}
	return r.catalogs[catalogType].Clone(), nil
}

func (*fakeRelease) DownloadApplication(context.Context) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("unexpected DownloadApplication call")
}

func (r *fakeRelease) ListResources(_ context.Context, filter string) ([]resourceapi.Resource, error) {
	r.mu.Lock()
	r.listFilter = filter
	r.mu.Unlock()
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.resources, nil
}

func (r *fakeRelease) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	r.mu.Lock()
	r.downloadCalls = append(r.downloadCalls, resourcePath)
	hook := r.downloadHook
	r.mu.Unlock()
	if hook != nil {
		return hook(ctx, resourcePath)
	}
	if err := r.downloadErrs[resourcePath]; err != nil {
		return nil, 0, err
	}
	data, ok := r.payloads[resourcePath]
	if !ok {
		return nil, 0, resourceapi.ErrResourceNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}

func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.Walk(dir, func(_ string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if !info.IsDir() {
			assert.False(
				t,
				strings.HasPrefix(info.Name(), ".atomic-") && strings.HasSuffix(info.Name(), ".tmp"),
				"leftover temp file found: %s", info.Name(),
			)
		}
		return nil
	})
	require.NoError(t, err)
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func TestVersionCommandVerboseAndWithoutPatch(t *testing.T) {
	t.Parallel()

	t.Run("default with verbose prints single line to stdout and logs to stderr", func(t *testing.T) {
		t.Parallel()
		rel := &fakeRelease{
			server:       resourceapi.ServerGlobal,
			version:      "1.2.3",
			patchVersion: "123",
		}
		fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

		for _, alias := range []string{"version", "v", "ver"} {
			var stdout, stderr bytes.Buffer
			code := cli.ExecuteContext(context.Background(), cli.Config{
				Version: "1.0.0",
				Out:     &stdout,
				Err:     &stderr,
				Args:    []string{"-v", alias, "-s", "global"},
				NewClient: func(server resourceapi.Server) (resourceapi.Client, error) {
					assert.Equal(t, resourceapi.ServerGlobal, server)
					return fc, nil
				},
			})

			assert.Equal(t, 0, code)
			assert.Equal(t, "1.2.3-123\n", stdout.String())
			assert.Contains(t, stderr.String(), "verbose mode enabled")
			assert.Contains(t, stderr.String(), "version completed after")
			assert.NotContains(t, stdout.String(), "level=")
		}
	})

	t.Run("without-patch prints trailing dash and skips Resolve", func(t *testing.T) {
		t.Parallel()
		fc := &fakeClient{
			server:        resourceapi.ServerJapan,
			latestVersion: "1.2.3",
			resolveErr:    errors.New("Resolve must not be called when --without-patch is set"),
		}

		var stdout, stderr bytes.Buffer
		code := cli.ExecuteContext(context.Background(), cli.Config{
			Out:  &stdout,
			Err:  &stderr,
			Args: []string{"-v", "version", "-s", "jp", "--without-patch"},
			NewClient: func(server resourceapi.Server) (resourceapi.Client, error) {
				assert.Equal(t, resourceapi.ServerJapan, server)
				return fc, nil
			},
		})

		assert.Equal(t, 0, code)
		assert.Equal(t, "1.2.3-\n", stdout.String())
		assert.Equal(t, 1, fc.latestCalls)
		assert.Equal(t, 0, fc.resolveCalls)
		assert.Contains(t, stderr.String(), "verbose mode enabled")
	})
}

func TestVersionCommandRejectsInvalidServer(t *testing.T) {
	t.Parallel()

	called := false
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			called = true
			return nil, errors.New("unexpected factory call")
		},
	})
	cmd.SetArgs([]string{"version", "-s", "invalid"})

	err := cmd.ExecuteContext(context.Background())
	require.ErrorIs(t, err, cli.ErrInvalidServer)
	assert.False(t, called)
	assert.Empty(t, stdout.String())
}

func TestRootCommandErrorsAndPanicRecovery(t *testing.T) {
	t.Parallel()

	t.Run("unknown subcommand exits 1 and keeps stdout empty", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := cli.ExecuteContext(context.Background(), cli.Config{
			Version: "test",
			Out:     &stdout,
			Err:     &stderr,
			Args:    []string{"does-not-exist"},
		})

		assert.Equal(t, 1, code)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "unknown command")
	})

	t.Run("recovers panic from dependency into timed error", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		cmd := cli.NewRootCommand(cli.Config{
			Out: &stdout,
			Err: &stderr,
			NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
				panic("unexpected boom")
			},
		})
		cmd.SetArgs([]string{"version", "-s", "global"})

		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "version failed after")
		assert.Contains(t, err.Error(), "unexpected boom")
		assert.Empty(t, stdout.String())
	})
}

func TestCatalogCommandWritesRawAndJSON(t *testing.T) {
	t.Parallel()

	rawBytes := []byte{0x00, 0x01, 0xfe, 0xff, 'B', 'I', 'N', 0x7f, 0x80}
	rel := &fakeRelease{
		server: resourceapi.ServerGlobal,
		catalogs: map[resourceapi.CatalogType]resourceapi.Catalog{
			resourceapi.CatalogTypeTableBundle: {
				Type: resourceapi.CatalogTypeTableBundle,
				Ext:  ".json",
				Data: []byte(`{"kind":"table"}`),
			},
			resourceapi.CatalogTypeMediaResources: {
				Type: resourceapi.CatalogTypeMediaResources,
				Ext:  ".json",
				Data: []byte(`{"kind":"media"}`),
			},
			resourceapi.CatalogTypeBundleDownloadInfo: {
				Type: resourceapi.CatalogTypeBundleDownloadInfo,
				Ext:  ".bytes",
				Data: rawBytes,
			},
		},
	}
	fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

	outDir := filepath.Join(t.TempDir(), "nested-out")
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(server resourceapi.Server) (resourceapi.Client, error) {
			assert.Equal(t, resourceapi.ServerGlobal, server)
			return fc, nil
		},
	})
	cmd.SetArgs([]string{"c", "-s", "gl", "-o", outDir, "--version", "1.96.484093"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	require.Len(t, fc.resolvedQueue, 1)
	assert.Equal(t, resourceapi.Target{Version: "1.96.484093"}, fc.resolvedQueue[0])
	assert.Equal(t, []resourceapi.CatalogType{
		resourceapi.CatalogTypeTableBundle,
		resourceapi.CatalogTypeMediaResources,
		resourceapi.CatalogTypeBundleDownloadInfo,
	}, rel.catalogCalls)

	gotRaw, err := os.ReadFile(filepath.Join(outDir, "BundleDownloadInfo.bytes"))
	require.NoError(t, err)
	assert.Equal(t, rawBytes, gotRaw)

	_, jsonStatErr := os.Stat(filepath.Join(outDir, "BundleDownloadInfo.json"))
	require.ErrorIs(t, jsonStatErr, os.ErrNotExist)

	for name, expectedKind := range map[string]string{
		"TableBundles.json":   "table",
		"MediaResources.json": "media",
	} {
		data, readErr := os.ReadFile(filepath.Join(outDir, name))
		require.NoError(t, readErr)
		var decoded map[string]string
		require.NoError(t, json.Unmarshal(data, &decoded))
		assert.Equal(t, expectedKind, decoded["kind"])
	}
	assertNoAtomicTempFiles(t, outDir)
}

func TestCatalogCommandVerAliasAndAllJSON(t *testing.T) {
	t.Parallel()

	rel := &fakeRelease{
		server: resourceapi.ServerJapan,
		catalogs: map[resourceapi.CatalogType]resourceapi.Catalog{
			resourceapi.CatalogTypeTableBundle: {
				Type: resourceapi.CatalogTypeTableBundle,
				Ext:  ".json",
				Data: []byte(`{"kind":"table"}`),
			},
			resourceapi.CatalogTypeMediaResources: {
				Type: resourceapi.CatalogTypeMediaResources,
				Ext:  ".json",
				Data: []byte(`{"kind":"media"}`),
			},
			resourceapi.CatalogTypeBundleDownloadInfo: {
				Type: resourceapi.CatalogTypeBundleDownloadInfo,
				Ext:  ".json",
				Data: []byte(`{"kind":"bundle-json"}`),
			},
		},
	}
	fc := &fakeClient{server: resourceapi.ServerJapan, release: rel}

	outDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(server resourceapi.Server) (resourceapi.Client, error) {
			assert.Equal(t, resourceapi.ServerJapan, server)
			return fc, nil
		},
	})
	cmd.SetArgs([]string{"catalog", "-s", "jp", "-o", outDir, "--ver", "1.76.488433"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	require.Len(t, fc.resolvedQueue, 1)
	assert.Equal(t, resourceapi.Target{Version: "1.76.488433"}, fc.resolvedQueue[0])

	bundleData, err := os.ReadFile(filepath.Join(outDir, "BundleDownloadInfo.json"))
	require.NoError(t, err)
	var decoded map[string]string
	require.NoError(t, json.Unmarshal(bundleData, &decoded))
	assert.Equal(t, "bundle-json", decoded["kind"])
	assertNoAtomicTempFiles(t, outDir)
}

func TestCatalogCommandRejectsUnsafeExt(t *testing.T) {
	t.Parallel()

	for _, badExt := range []string{"", ".", "bytes", "/../escape.bytes", "../escape.bytes", ".a/b", ".a\\b"} {
		t.Run("ext_"+badExt, func(t *testing.T) {
			t.Parallel()
			rel := &fakeRelease{
				server: resourceapi.ServerGlobal,
				catalogs: map[resourceapi.CatalogType]resourceapi.Catalog{
					resourceapi.CatalogTypeTableBundle:        {Ext: ".json", Data: []byte(`{}`)},
					resourceapi.CatalogTypeMediaResources:     {Ext: ".json", Data: []byte(`{}`)},
					resourceapi.CatalogTypeBundleDownloadInfo: {Ext: badExt, Data: []byte("raw")},
				},
			}
			fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

			outDir := t.TempDir()
			cmd := cli.NewRootCommand(cli.Config{
				Out: &bytes.Buffer{},
				Err: &bytes.Buffer{},
				NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
					return fc, nil
				},
			})
			cmd.SetArgs([]string{"catalog", "-s", "global", "-o", outDir})

			err := cmd.ExecuteContext(context.Background())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid catalog extension")
			assertNoAtomicTempFiles(t, outDir)
		})
	}
}

func TestCatalogCommandRejectsInvalidServerAndPropagatesErrors(t *testing.T) {
	t.Parallel()

	called := false
	cmd := cli.NewRootCommand(cli.Config{
		Out: &bytes.Buffer{},
		Err: &bytes.Buffer{},
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			called = true
			return nil, errors.New("unexpected factory call")
		},
	})
	cmd.SetArgs([]string{"catalog", "-s", "invalid", "-o", t.TempDir()})
	err := cmd.ExecuteContext(context.Background())
	require.ErrorIs(t, err, cli.ErrInvalidServer)
	assert.False(t, called)

	boom := errors.New("upstream 403")
	rel := &fakeRelease{
		server: resourceapi.ServerGlobal,
		catalogs: map[resourceapi.CatalogType]resourceapi.Catalog{
			resourceapi.CatalogTypeTableBundle:        {Ext: ".json", Data: []byte(`{}`)},
			resourceapi.CatalogTypeMediaResources:     {Ext: ".json", Data: []byte(`{}`)},
			resourceapi.CatalogTypeBundleDownloadInfo: {},
		},
		catalogErrs: map[resourceapi.CatalogType]error{
			resourceapi.CatalogTypeTableBundle:        nil,
			resourceapi.CatalogTypeMediaResources:     nil,
			resourceapi.CatalogTypeBundleDownloadInfo: boom,
		},
	}
	fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}
	outDir := t.TempDir()
	cmd2 := cli.NewRootCommand(cli.Config{
		Out: &bytes.Buffer{},
		Err: &bytes.Buffer{},
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return fc, nil
		},
	})
	cmd2.SetArgs([]string{"catalog", "-s", "global", "-o", outDir})

	err2 := cmd2.ExecuteContext(context.Background())
	require.ErrorIs(t, err2, boom)
	assertNoAtomicTempFiles(t, outDir)
}

func TestListCommandPlainSortedOutput(t *testing.T) {
	t.Parallel()

	rel := &fakeRelease{
		server: resourceapi.ServerJapan,
		resources: []resourceapi.Resource{
			{Path: "z/file.zip", Size: 20, Hash: "abcd", HashAlgorithm: resourceapi.HashAlgorithmCRC32},
			{Path: "a/file.zip", Size: 10, Hash: "1234", HashAlgorithm: resourceapi.HashAlgorithmCRC32},
			{Path: "m/file.zip", Size: 15, Hash: "5678", HashAlgorithm: resourceapi.HashAlgorithmCRC32},
		},
	}
	fc := &fakeClient{server: resourceapi.ServerJapan, release: rel}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return fc, nil
		},
	})
	cmd.SetArgs([]string{"ls", "-s", "jp", "-f", "**/*.zip", "--version", "1.76.0", "--patch", "r99"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Equal(t, "a/file.zip\nm/file.zip\nz/file.zip\n", stdout.String())
	assert.Equal(t, "**/*.zip", rel.listFilter)
	assert.Empty(t, rel.downloadCalls)
	require.Len(t, fc.resolvedQueue, 1)
	assert.Equal(t, resourceapi.Target{Version: "1.76.0", PatchVersion: "r99"}, fc.resolvedQueue[0])
}

func TestListCommandJSONAndEmptyArray(t *testing.T) {
	t.Parallel()

	rel := &fakeRelease{
		server: resourceapi.ServerGlobal,
		resources: []resourceapi.Resource{
			{Path: "b.bytes", Size: 42, Hash: "ff00", HashAlgorithm: resourceapi.HashAlgorithmMD5},
			{Path: "a.bytes", Size: 7, Hash: "00ff", HashAlgorithm: resourceapi.HashAlgorithmMD5},
		},
	}
	fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return fc, nil
		},
	})
	cmd.SetArgs([]string{"-v", "list", "-s", "gl", "--json"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	var got []resourceapi.Resource
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	require.Len(t, got, 2)
	assert.Equal(t, "a.bytes", got[0].Path)
	assert.Equal(t, "b.bytes", got[1].Path)
	assert.Equal(t, resourceapi.HashAlgorithmMD5, got[0].HashAlgorithm)
	assert.Empty(t, rel.downloadCalls)

	emptyRel := &fakeRelease{server: resourceapi.ServerGlobal, resources: nil}
	emptyClient := &fakeClient{server: resourceapi.ServerGlobal, release: emptyRel}
	var emptyOut, emptyErr bytes.Buffer
	cmdEmpty := cli.NewRootCommand(cli.Config{
		Out: &emptyOut,
		Err: &emptyErr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return emptyClient, nil
		},
	})
	cmdEmpty.SetArgs([]string{"list", "-s", "global", "--json"})
	require.NoError(t, cmdEmpty.ExecuteContext(context.Background()))
	assert.Equal(t, "[]\n", emptyOut.String())
}

func TestDownloadCommandValidationAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("rejects non-positive concurrency immediately without hitting client", func(t *testing.T) {
		t.Parallel()
		for _, concurrency := range []string{"0", "-2"} {
			called := false
			cmd := cli.NewRootCommand(cli.Config{
				Out: &bytes.Buffer{},
				Err: &bytes.Buffer{},
				NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
					called = true
					return nil, errors.New("should not be called")
				},
			})
			cmd.SetArgs([]string{"dl", "-s", "global", "-o", t.TempDir(), "-c", concurrency})

			err := cmd.ExecuteContext(context.Background())
			require.ErrorIs(t, err, downloader.ErrInvalidConcurrency)
			assert.False(t, called)
		}
	})

	t.Run("requires --version and --patch together", func(t *testing.T) {
		t.Parallel()
		cmd := cli.NewRootCommand(cli.Config{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
		cmd.SetArgs([]string{"download", "-s", "global", "-o", t.TempDir(), "--version", "1.2.3"})
		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "version")
		assert.Contains(t, err.Error(), "patch")
	})

	t.Run("context cancellation aborts download cleanly without leaving temp files", func(t *testing.T) {
		t.Parallel()
		outDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())

		rel := &fakeRelease{
			server:    resourceapi.ServerGlobal,
			resources: []resourceapi.Resource{{Path: "slow.bin", Size: 100}},
			downloadHook: func(reqCtx context.Context, _ string) (io.ReadCloser, int64, error) {
				cancel()
				return nil, 0, reqCtx.Err()
			},
		}
		fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

		cmd := cli.NewRootCommand(cli.Config{
			Out: &bytes.Buffer{},
			Err: &bytes.Buffer{},
			NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
				return fc, nil
			},
		})
		cmd.SetArgs([]string{"dl", "-s", "global", "-o", outDir, "-c", "1"})

		err := cmd.ExecuteContext(ctx)
		require.ErrorIs(t, err, context.Canceled)
		assertNoAtomicTempFiles(t, outDir)
	})
}

func TestDownloadCommandSkipsCachedAndKeepsStdoutClean(t *testing.T) {
	t.Parallel()

	outDir := t.TempDir()
	cachedContent := []byte("already-on-disk")
	freshContent := []byte("fresh-download-body")

	cachedPath := filepath.Join(outDir, "Preload", "cached.bin")
	require.NoError(t, os.MkdirAll(filepath.Dir(cachedPath), 0o755))
	require.NoError(t, os.WriteFile(cachedPath, cachedContent, 0o600))

	rel := &fakeRelease{
		server: resourceapi.ServerGlobal,
		resources: []resourceapi.Resource{
			{
				Path:          `Preload\cached.bin`,
				Size:          int64(len(cachedContent)),
				Hash:          strings.ToUpper(md5Hex(cachedContent)),
				HashAlgorithm: resourceapi.HashAlgorithmMD5,
			},
			{
				Path:          `GameData\fresh.bin`,
				Size:          int64(len(freshContent)),
				Hash:          md5Hex(freshContent),
				HashAlgorithm: resourceapi.HashAlgorithmMD5,
			},
		},
		payloads: map[string][]byte{
			"GameData/fresh.bin": freshContent,
		},
	}
	fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return fc, nil
		},
	})
	cmd.SetArgs([]string{
		"-v", "d", "-s", "gl", "-o", outDir,
		"--version", "1.96.1", "--patch", "300", "-c", "2",
	})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "verbose mode enabled")
	assert.Equal(t, []string{"GameData/fresh.bin"}, rel.downloadCalls)
	require.Len(t, fc.resolvedQueue, 1)
	assert.Equal(t, resourceapi.Target{Version: "1.96.1", PatchVersion: "300"}, fc.resolvedQueue[0])

	gotFresh, err := os.ReadFile(filepath.Join(outDir, "GameData", "fresh.bin"))
	require.NoError(t, err)
	assert.Equal(t, freshContent, gotFresh)
	assertNoAtomicTempFiles(t, outDir)
}

func TestDownloadCommandCancelAfterStreamOpensPreservesExistingFile(t *testing.T) {
	t.Parallel()

	outDir := t.TempDir()
	existingPath := filepath.Join(outDir, "data.bin")
	require.NoError(t, os.WriteFile(existingPath, []byte("keep"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rel := &fakeRelease{
		server:    resourceapi.ServerGlobal,
		resources: []resourceapi.Resource{{Path: "data.bin", Size: 4}},
		downloadHook: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			// Cancel after the stream opens and before downloadAttempt emits its first progress event.
			cancel()
			return io.NopCloser(bytes.NewReader([]byte("data"))), 4, nil
		},
	}
	fc := &fakeClient{server: resourceapi.ServerGlobal, release: rel}

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
		NewClient: func(resourceapi.Server) (resourceapi.Client, error) {
			return fc, nil
		},
	})
	cmd.SetArgs([]string{"dl", "-s", "global", "-o", outDir, "-c", "1"})

	err := cmd.ExecuteContext(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "download failed after")
	assert.Empty(t, stdout.String())

	got, readErr := os.ReadFile(existingPath)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("keep"), got)
	assertNoAtomicTempFiles(t, outDir)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func buildDownstreamLogFixture(t *testing.T, zipName, unsupportedName string) string {
	t.Helper()
	srcDir := t.TempDir()
	zipData := buildCLIEncryptedZip(t, zipName, map[string][]byte{
		"sample.json": []byte(`{"ok":true}`),
	}, -1)
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, zipName), zipData, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, unsupportedName), []byte("skip-me"), 0o600))
	return srcDir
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

func TestCLIDownstreamLoggingIsolationAndModes(t *testing.T) {
	var defaultLog syncBuffer
	sentinelDefault := slog.New(slog.NewTextHandler(&defaultLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	setDefaultLogger(t, sentinelDefault)

	srcDir := buildDownstreamLogFixture(t, "HexaMap.zip", "ignored_note.txt")

	t.Run("Execute routes downstream debug and warn to cfg.Err without mutating default logger", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := cli.Execute(cli.Config{
			Version: "test",
			Out:     &stdout,
			Err:     &stderr,
			Args:    []string{"-v", "extract", "-s", "jp", "-i", srcDir, "-o", t.TempDir()},
		})
		assert.Equal(t, 0, code)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "Deriving key from zip filename")
		assert.Contains(t, stderr.String(), "HexaMap.zip")
		assert.Contains(t, stderr.String(), "unsupported file format; skipping file")
		assert.Contains(t, stderr.String(), "ignored_note.txt")
		assert.Empty(t, defaultLog.String())
		assert.Same(t, sentinelDefault, slog.Default())
	})

	t.Run("ExecuteContext routes downstream logs and respects non-verbose level", func(t *testing.T) {
		var verboseOut, verboseErr bytes.Buffer
		code := cli.ExecuteContext(context.Background(), cli.Config{
			Version: "test",
			Out:     &verboseOut,
			Err:     &verboseErr,
			Args:    []string{"-v", "extract", "-s", "jp", "-i", srcDir, "-o", t.TempDir()},
		})
		assert.Equal(t, 0, code)
		assert.Empty(t, verboseOut.String())
		assert.Contains(t, verboseErr.String(), "Deriving key from zip filename")
		assert.Contains(t, verboseErr.String(), "unsupported file format; skipping file")

		var quietOut, quietErr bytes.Buffer
		code = cli.ExecuteContext(context.Background(), cli.Config{
			Version: "test",
			Out:     &quietOut,
			Err:     &quietErr,
			Args:    []string{"extract", "-s", "jp", "-i", srcDir, "-o", t.TempDir()},
		})
		assert.Equal(t, 0, code)
		assert.Empty(t, quietOut.String())
		assert.NotContains(t, quietErr.String(), "Deriving key from zip filename")
		assert.Contains(t, quietErr.String(), "unsupported file format; skipping file")
		assert.Empty(t, defaultLog.String())
	})
}

func TestCLIRootCommandLoggingFailureAndCancel(t *testing.T) {
	var defaultLog syncBuffer
	setDefaultLogger(t, slog.New(slog.NewTextHandler(&defaultLog, &slog.HandlerOptions{Level: slog.LevelDebug})))

	srcDir := buildDownstreamLogFixture(t, "HexaMap.zip", "ignored_note.txt")

	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.Config{
		Out: &stdout,
		Err: &stderr,
	})
	cmd.SetArgs([]string{"-v", "extract", "-s", "jp", "-i", srcDir, "-o", t.TempDir()})
	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "Deriving key from zip filename")
	assert.Contains(t, stderr.String(), "unsupported file format; skipping file")

	var failOut, failErr bytes.Buffer
	failCmd := cli.NewRootCommand(cli.Config{Out: &failOut, Err: &failErr})
	missingPath := filepath.Join(t.TempDir(), "missing")
	failCmd.SetArgs([]string{"-v", "extract", "-s", "jp", "-i", missingPath, "-o", t.TempDir()})
	require.Error(t, failCmd.ExecuteContext(context.Background()))
	assert.Empty(t, failOut.String())
	assert.Contains(t, failErr.String(), "verbose mode enabled")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var cancelOut, cancelErr bytes.Buffer
	cancelCode := cli.ExecuteContext(ctx, cli.Config{
		Out:  &cancelOut,
		Err:  &cancelErr,
		Args: []string{"-v", "extract", "-s", "jp", "-i", srcDir, "-o", t.TempDir()},
	})
	assert.Equal(t, 1, cancelCode)
	assert.Empty(t, cancelOut.String())
	assert.Contains(t, cancelErr.String(), "context canceled")
	assert.Empty(t, defaultLog.String())
}

func TestCLIConcurrentInvocationsDoNotMixLogs(t *testing.T) {
	var defaultLog syncBuffer
	setDefaultLogger(t, slog.New(slog.NewTextHandler(&defaultLog, &slog.HandlerOptions{Level: slog.LevelDebug})))

	alphaSrc := buildDownstreamLogFixture(t, "AlphaMap.zip", "alpha_only.txt")
	betaSrc := buildDownstreamLogFixture(t, "BetaMap.zip", "beta_only.txt")

	const iterations = 8
	for range iterations {
		var alphaOut, alphaErr, betaOut, betaErr syncBuffer
		start := make(chan struct{})
		var wg sync.WaitGroup
		var alphaCode, betaCode int

		wg.Go(func() {
			<-start
			alphaCode = cli.Execute(cli.Config{
				Version: "test",
				Out:     &alphaOut,
				Err:     &alphaErr,
				Args:    []string{"-v", "extract", "-s", "jp", "-i", alphaSrc, "-o", t.TempDir()},
			})
		})
		wg.Go(func() {
			<-start
			betaCode = cli.Execute(cli.Config{
				Version: "test",
				Out:     &betaOut,
				Err:     &betaErr,
				Args:    []string{"extract", "-s", "jp", "-i", betaSrc, "-o", t.TempDir()},
			})
		})

		close(start)
		wg.Wait()

		assert.Equal(t, 0, alphaCode)
		assert.Equal(t, 0, betaCode)
		assert.Empty(t, alphaOut.String())
		assert.Empty(t, betaOut.String())

		aLog := alphaErr.String()
		bLog := betaErr.String()
		assert.Contains(t, aLog, "AlphaMap.zip")
		assert.Contains(t, aLog, "alpha_only.txt")
		assert.NotContains(t, aLog, "BetaMap.zip")
		assert.NotContains(t, aLog, "beta_only.txt")

		assert.Contains(t, bLog, "beta_only.txt")
		assert.NotContains(t, bLog, "Deriving key from zip filename")
		assert.NotContains(t, bLog, "AlphaMap.zip")
		assert.NotContains(t, bLog, "alpha_only.txt")
	}
	assert.Empty(t, defaultLog.String())
}
