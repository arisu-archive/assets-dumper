package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/cmd/catalog"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type fakeCatalogClient struct {
	version   string
	catalogs  map[resourceapi.CatalogType]any
	errByType map[resourceapi.CatalogType]error
	requested []resourceapi.CatalogType
}

func (*fakeCatalogClient) DownloadResource(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("unexpected DownloadResource call")
}

func (*fakeCatalogClient) DownloadApplication(context.Context) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("unexpected DownloadApplication call")
}

func (*fakeCatalogClient) DownloadPatch(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("unexpected DownloadPatch call")
}

func (*fakeCatalogClient) ListPatches(context.Context, string) ([]resourceapi.Resource, error) {
	return nil, errors.New("unexpected ListPatches call")
}

func (*fakeCatalogClient) ListResources(context.Context, string) ([]resourceapi.Resource, error) {
	return nil, errors.New("unexpected ListResources call")
}

func (f *fakeCatalogClient) GetCatalog(_ context.Context, catalogType resourceapi.CatalogType) (any, error) {
	f.requested = append(f.requested, catalogType)
	if err := f.errByType[catalogType]; err != nil {
		return nil, err
	}
	return f.catalogs[catalogType], nil
}

func (*fakeCatalogClient) GetLatestVersion(context.Context) (string, error) {
	return "", errors.New("unexpected GetLatestVersion call")
}

func (*fakeCatalogClient) GetLatestPatchVersion(context.Context) (string, error) {
	return "", errors.New("unexpected GetLatestPatchVersion call")
}

func (*fakeCatalogClient) IsResourceCached(context.Context, resourceapi.Resource, string) bool {
	return false
}

func (f *fakeCatalogClient) WithVersion(version string) resourceapi.Client {
	f.version = version
	return f
}

func (f *fakeCatalogClient) WithPatchVersion(string) resourceapi.Client {
	return f
}

func assertNoCatalogTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(
			t,
			strings.HasPrefix(entry.Name(), ".catalog-"),
			"leftover temp catalog file found: %s", entry.Name(),
		)
	}
}

func TestCatalogCommandWritesRawBinaryAndJSON(t *testing.T) {
	t.Parallel()

	rawBytes := []byte{0x00, 0x01, 0xfe, 0xff, 'B', 'I', 'N', 0x7f, 0x80}
	fake := &fakeCatalogClient{
		catalogs: map[resourceapi.CatalogType]any{
			resourceapi.CatalogTypeTableBundle:    map[string]string{"kind": "table"},
			resourceapi.CatalogTypeMediaResources: map[string]string{"kind": "media"},
			resourceapi.CatalogTypeBundleDownloadInfo: resourceapi.RawCatalog{
				Ext:  ".bytes",
				Data: rawBytes,
			},
		},
	}

	var gotServer resourceapi.Server
	outDir := filepath.Join(t.TempDir(), "nested-out")
	var stdout, stderr bytes.Buffer
	cmd := catalog.NewCommand(catalog.WithClientFactory(func(s resourceapi.Server) (resourceapi.Client, error) {
		gotServer = s
		return fake, nil
	})).Command()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"-s", "gl", "-o", outDir, "--version", "1.96.484093"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Equal(t, resourceapi.ServerGlobal, gotServer)
	assert.Equal(t, "1.96.484093", fake.version)
	assert.Equal(t, []resourceapi.CatalogType{
		resourceapi.CatalogTypeTableBundle,
		resourceapi.CatalogTypeMediaResources,
		resourceapi.CatalogTypeBundleDownloadInfo,
	}, fake.requested)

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
	assertNoCatalogTempFiles(t, outDir)
}

func TestCatalogCommandWritesAllJSONControl(t *testing.T) {
	t.Parallel()

	fake := &fakeCatalogClient{
		catalogs: map[resourceapi.CatalogType]any{
			resourceapi.CatalogTypeTableBundle:        map[string]string{"kind": "table"},
			resourceapi.CatalogTypeMediaResources:     map[string]string{"kind": "media"},
			resourceapi.CatalogTypeBundleDownloadInfo: map[string]string{"kind": "bundle-json"},
		},
	}

	var gotServer resourceapi.Server
	outDir := t.TempDir()
	cmd := catalog.NewCommand(catalog.WithClientFactory(func(s resourceapi.Server) (resourceapi.Client, error) {
		gotServer = s
		return fake, nil
	})).Command()
	cmd.SetArgs([]string{"-s", "jp", "-o", outDir, "--ver", "1.76.488433"})

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Equal(t, resourceapi.ServerJapan, gotServer)
	assert.Equal(t, "1.76.488433", fake.version)

	bundleData, err := os.ReadFile(filepath.Join(outDir, "BundleDownloadInfo.json"))
	require.NoError(t, err)
	var decoded map[string]string
	require.NoError(t, json.Unmarshal(bundleData, &decoded))
	assert.Equal(t, "bundle-json", decoded["kind"])

	_, bytesStatErr := os.Stat(filepath.Join(outDir, "BundleDownloadInfo.bytes"))
	require.ErrorIs(t, bytesStatErr, os.ErrNotExist)
	assertNoCatalogTempFiles(t, outDir)
}

func TestCatalogCommandPointerAndInvalidRawCatalog(t *testing.T) {
	t.Parallel()

	t.Run("accepts pointer RawCatalog", func(t *testing.T) {
		t.Parallel()
		payload := []byte{0xde, 0xad, 0xbe, 0xef}
		fake := &fakeCatalogClient{
			catalogs: map[resourceapi.CatalogType]any{
				resourceapi.CatalogTypeTableBundle:        map[string]int{"a": 1},
				resourceapi.CatalogTypeMediaResources:     map[string]int{"b": 2},
				resourceapi.CatalogTypeBundleDownloadInfo: &resourceapi.RawCatalog{Ext: ".bytes", Data: payload},
			},
		}
		outDir := t.TempDir()
		cmd := catalog.NewCommand(catalog.WithClientFactory(func(resourceapi.Server) (resourceapi.Client, error) {
			return fake, nil
		})).Command()
		cmd.SetArgs([]string{"-s", "global", "-o", outDir})

		require.NoError(t, cmd.ExecuteContext(context.Background()))
		got, err := os.ReadFile(filepath.Join(outDir, "BundleDownloadInfo.bytes"))
		require.NoError(t, err)
		assert.Equal(t, payload, got)
	})

	t.Run("rejects typed-nil RawCatalog", func(t *testing.T) {
		t.Parallel()
		var nilRaw *resourceapi.RawCatalog
		fake := &fakeCatalogClient{
			catalogs: map[resourceapi.CatalogType]any{
				resourceapi.CatalogTypeTableBundle:        map[string]int{"a": 1},
				resourceapi.CatalogTypeMediaResources:     map[string]int{"b": 2},
				resourceapi.CatalogTypeBundleDownloadInfo: nilRaw,
			},
		}
		outDir := t.TempDir()
		cmd := catalog.NewCommand(catalog.WithClientFactory(func(resourceapi.Server) (resourceapi.Client, error) {
			return fake, nil
		})).Command()
		cmd.SetArgs([]string{"-s", "global", "-o", outDir})

		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nil raw catalog")
		_, jsonStatErr := os.Stat(filepath.Join(outDir, "BundleDownloadInfo.json"))
		require.ErrorIs(t, jsonStatErr, os.ErrNotExist)
	})
}

func TestCatalogCommandRejectsUnsafeRawCatalogExt(t *testing.T) {
	t.Parallel()

	for _, badExt := range []string{"", ".", "bytes", "/../escape.bytes", "../escape.bytes", ".a/b", ".a\\b"} {
		t.Run("ext_"+badExt, func(t *testing.T) {
			t.Parallel()
			fake := &fakeCatalogClient{
				catalogs: map[resourceapi.CatalogType]any{
					resourceapi.CatalogTypeTableBundle:    map[string]int{"a": 1},
					resourceapi.CatalogTypeMediaResources: map[string]int{"b": 2},
					resourceapi.CatalogTypeBundleDownloadInfo: resourceapi.RawCatalog{
						Ext:  badExt,
						Data: []byte("raw"),
					},
				},
			}
			outDir := t.TempDir()
			factory := func(resourceapi.Server) (resourceapi.Client, error) {
				return fake, nil
			}
			cmd := catalog.NewCommand(catalog.WithClientFactory(factory)).Command()
			cmd.SetArgs([]string{"-s", "global", "-o", outDir})

			err := cmd.ExecuteContext(context.Background())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid raw catalog extension")
			assertNoCatalogTempFiles(t, outDir)
		})
	}
}

func TestCatalogCommandErrors(t *testing.T) {
	t.Parallel()

	t.Run("rejects invalid server without creating client", func(t *testing.T) {
		t.Parallel()
		called := false
		cmd := catalog.NewCommand(catalog.WithClientFactory(func(resourceapi.Server) (resourceapi.Client, error) {
			called = true
			return nil, errors.New("unexpected factory call")
		})).Command()
		cmd.SetArgs([]string{"-s", "invalid", "-o", t.TempDir()})

		err := cmd.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid server")
		assert.False(t, called)
	})

	t.Run("propagates GetCatalog error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("upstream 403")
		fake := &fakeCatalogClient{
			catalogs: map[resourceapi.CatalogType]any{
				resourceapi.CatalogTypeTableBundle:        map[string]int{"a": 1},
				resourceapi.CatalogTypeMediaResources:     map[string]int{"b": 2},
				resourceapi.CatalogTypeBundleDownloadInfo: nil,
			},
			errByType: map[resourceapi.CatalogType]error{
				resourceapi.CatalogTypeTableBundle:        nil,
				resourceapi.CatalogTypeMediaResources:     nil,
				resourceapi.CatalogTypeBundleDownloadInfo: boom,
			},
		}
		outDir := t.TempDir()
		cmd := catalog.NewCommand(catalog.WithClientFactory(func(resourceapi.Server) (resourceapi.Client, error) {
			return fake, nil
		})).Command()
		cmd.SetArgs([]string{"-s", "global", "-o", outDir})

		err := cmd.ExecuteContext(context.Background())
		require.ErrorIs(t, err, boom)
		assertNoCatalogTempFiles(t, outDir)
	})
}
