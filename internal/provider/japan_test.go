package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func newJapanTestClient(srv *httptest.Server) *provider.JapanClient {
	return provider.NewJapanClient(srv.Client(), provider.JapanEndpoints{
		APKTemplateURL:             srv.URL + "/apk/%s/output.xapk",
		GetAssetsVersionURL:        srv.URL + "/com.YostarJP.BlueArchive/%s/GameMainConfig.json",
		GetClientVersionURL:        srv.URL + "/com.YostarJP.BlueArchive/version.txt",
		AddressablesCatalogURLRoot: srv.URL + "/cdn/%s",
	})
}

type japanFixture struct {
	srv                *httptest.Server
	leadingZeroPayload []byte
	leadingZeroCRC     uint32
	tableCatalogBytes  []byte
	totalCalls         atomic.Int32
	tableCatalogCalls  atomic.Int32
	mediaCatalogCalls  atomic.Int32
	bundleInfoCalls    atomic.Int32
	resolveCalls       atomic.Int32
}

func newJapanFixture(t *testing.T) *japanFixture {
	t.Helper()
	f := &japanFixture{}
	for i := range 2000 {
		candidate := fmt.Appendf(nil, "leading-zero-crc-payload-%d", i)
		crc := crc32.ChecksumIEEE(candidate)
		if crc < 0x01000000 {
			f.leadingZeroPayload = candidate
			f.leadingZeroCRC = crc
			break
		}
	}
	require.NotEmpty(t, f.leadingZeroPayload)

	var err error
	f.tableCatalogBytes, err = memorypack.Serialize(&provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"rootmotion.zip": {
				Path:     "RootMotion.zip",
				Bytes:    1234,
				Crc:      0x00abcdef,
				Includes: []string{"rawdata/rootmotion/a.bytes"},
			},
		},
		TablePatchPack: map[string]provider.JapanTablePatchPack{
			"TablePatchPack_GroundGrid_13.zip": {
				Name: "TablePatchPack_GroundGrid_13.zip",
				Size: int64(len(f.leadingZeroPayload)),
				Crc:  int64(f.leadingZeroCRC),
				BundleFiles: []provider.JapanTableBundle{{
					Path:     "rb_01_EN0015_p01_d.zip",
					Bytes:    512,
					Crc:      0x007beaac,
					Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
				}},
			},
		},
	})
	require.NoError(t, err)

	mediaCatalogBytes, err := memorypack.Serialize(&provider.JapanMediaCatalog{
		MediaBundles: map[string]provider.JapanMediaBundle{
			"media1": {Path: `media\image1.png`, Bytes: 10, Crc: 0x00000000},
			"media2": {Path: "media/audio/sound1.mp3", Bytes: 20, Crc: 0x12345678},
		},
	})
	require.NoError(t, err)

	// Include omitted Crc, explicit Crc: 0, and non-zero Crc entries.
	bundleInfoJSON := []byte(`{
		"Milestone":"1.0",
		"PatchVersion":42,
		"FullPatchPacks":[
			{"PackName":"pack_omitted_crc","PackSize":50},
			{"PackName":"pack_zero_crc","PackSize":60,"Crc":0},
			{"PackName":"patchpack1","PackSize":99,"Crc":168496141}
		]
	}`)

	f.srv = httptest.NewServer(newJapanHandler(f, mediaCatalogBytes, bundleInfoJSON))
	t.Cleanup(f.srv.Close)
	return f
}

func newJapanHandler(f *japanFixture, mediaCatalogBytes, bundleInfoJSON []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.totalCalls.Add(1)
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/com.YostarJP.BlueArchive/version.txt":
			_, _ = io.WriteString(w, "1.2.3")
		case "/com.YostarJP.BlueArchive/1.2.3/GameMainConfig.json":
			f.resolveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(provider.JapanServerInfoData{
				ServerInfoDataURL:      f.srv.URL + "/serverinfo.json",
				DefaultConnectionGroup: "Prod",
			})
		case "/serverinfo.json":
			_ = json.NewEncoder(w).Encode(provider.JapanVersionCheckResponse{
				ConnectionGroups: []provider.JapanConnectionGroup{{
					Name: "Prod",
					OverrideConnectionGroups: []provider.JapanOverrideConnectionGroup{
						{Name: "Old", AddressablesCatalogURLRoot: f.srv.URL + "/r1_old"},
						{Name: "Current", AddressablesCatalogURLRoot: f.srv.URL + "/r2_current"},
					},
				}},
			})
		case "/r2_current/TableBundles/TableCatalog.bytes":
			f.tableCatalogCalls.Add(1)
			_, _ = w.Write(f.tableCatalogBytes)
		case "/r2_current/MediaResources/Catalog/MediaCatalog.bytes":
			f.mediaCatalogCalls.Add(1)
			_, _ = w.Write(mediaCatalogBytes)
		case "/r2_current/Android_PatchPack/BundlePackingInfo.json":
			f.bundleInfoCalls.Add(1)
			_, _ = w.Write(bundleInfoJSON)
		case "/r2_current/TableBundles/blocked.zip":
			w.WriteHeader(http.StatusForbidden)
		case "/r2_current/TableBundles/error.zip":
			w.WriteHeader(http.StatusInternalServerError)
		case "/r2_current/TableBundles/RootMotion.zip":
			_, _ = io.WriteString(w, "root-motion-bytes")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestJapanLatestVersion(t *testing.T) {
	t.Parallel()

	t.Run("trims whitespace and does not query patch metadata", func(t *testing.T) {
		t.Parallel()
		var verCalls, configCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/com.YostarJP.BlueArchive/version.txt" {
				verCalls.Add(1)
				_, _ = io.WriteString(w, " 1.2.3\n")
				return
			}
			configCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		c := newJapanTestClient(srv)
		assert.Equal(t, resourceapi.ServerJapan, c.Server())

		ver, err := c.LatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "1.2.3", ver)
		assert.Equal(t, int32(1), verCalls.Load())
		assert.Zero(t, configCalls.Load())
	})

	t.Run("rejects HTTP 500 and invalid HTML body", func(t *testing.T) {
		t.Parallel()
		srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv500.Close()
		_, err := newJapanTestClient(srv500).LatestVersion(context.Background())
		require.Error(t, err)

		srvHTML := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>not found</html>")
		}))
		defer srvHTML.Close()
		_, err = newJapanTestClient(srvHTML).LatestVersion(context.Background())
		require.ErrorIs(t, err, resourceapi.ErrInvalidBuildVersion)
	})
}

func TestJapanResolvePinnedAndNoDeltaSource(t *testing.T) {
	t.Parallel()

	var configCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/cdn/r94_abc123/images/icon1.png":
			_, _ = io.WriteString(w, "pinned-jp-data")
		case "/apk/1.2.3/output.xapk":
			_, _ = io.WriteString(w, "jp-apk")
		default:
			configCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newJapanTestClient(srv)
	ctx := context.Background()

	for _, bad := range []string{"../escape", "a/b", "bad?q=1", "has space"} {
		rel, err := c.Resolve(ctx, resourceapi.Target{Version: "1.2.3", PatchVersion: bad})
		assert.Nil(t, rel)
		require.ErrorIs(t, err, resourceapi.ErrInvalidPatchVersion, "patch=%q", bad)
	}
	assert.Zero(t, configCalls.Load())

	rel, err := c.Resolve(ctx, resourceapi.Target{Version: "1.2.3", PatchVersion: "r94_abc123"})
	require.NoError(t, err)
	assert.Equal(t, resourceapi.ServerJapan, rel.Server())
	assert.Equal(t, "1.2.3", rel.Version())
	assert.Equal(t, "r94_abc123", rel.PatchVersion())
	assert.Zero(t, configCalls.Load())

	_, implementsDelta := rel.(resourceapi.DeltaSource)
	assert.False(t, implementsDelta, "Japan Release must not implement DeltaSource")

	rc, size, err := rel.DownloadResource(ctx, "images/icon1.png")
	require.NoError(t, err)
	defer rc.Close()
	assert.Equal(t, int64(14), size)
	body, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, "pinned-jp-data", string(body))

	apkRC, apkSize, err := rel.DownloadApplication(ctx)
	require.NoError(t, err)
	defer apkRC.Close()
	assert.Equal(t, int64(6), apkSize)
	apkBody, err := io.ReadAll(apkRC)
	require.NoError(t, err)
	assert.Equal(t, "jp-apk", string(apkBody))
}

func TestJapanListResourcesRequestCountsAndCRC32Cache(t *testing.T) {
	t.Parallel()

	f := newJapanFixture(t)
	ctx := context.Background()
	rel, err := newJapanTestClient(f.srv).Resolve(ctx, resourceapi.Target{})
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", rel.Version())
	assert.Equal(t, "r2_current", rel.PatchVersion())
	assert.Equal(t, int32(3), f.totalCalls.Load())

	_, err = rel.ListResources(ctx, "[invalid")
	require.ErrorIs(t, err, doublestar.ErrBadPattern)
	assert.Equal(t, int32(3), f.totalCalls.Load())

	// Unpinned Resolve + ListResources must issue exactly 6 HTTP requests (1 per catalog).
	tableRes, err := rel.ListResources(ctx, "TableBundles/**")
	require.NoError(t, err)
	assert.Equal(t, int32(6), f.totalCalls.Load())
	assert.Equal(t, int32(1), f.tableCatalogCalls.Load())
	assert.Equal(t, int32(1), f.mediaCatalogCalls.Load())
	assert.Equal(t, int32(1), f.bundleInfoCalls.Load())

	expectedPack := resourceapi.Resource{
		Path:          "TableBundles/TablePatchPack_GroundGrid_13.zip",
		Size:          int64(len(f.leadingZeroPayload)),
		Hash:          fmt.Sprintf("%08x", f.leadingZeroCRC),
		HashAlgorithm: resourceapi.HashAlgorithmCRC32,
	}
	assert.Equal(t, []resourceapi.Resource{
		{
			Path:          "TableBundles/RootMotion.zip",
			Size:          1234,
			Hash:          "00abcdef",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
		{
			Path:          "TableBundles/TableCatalog.bytes",
			Size:          int64(len(f.tableCatalogBytes)),
			Hash:          fmt.Sprintf("%08x", crc32.ChecksumIEEE(f.tableCatalogBytes)),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
		expectedPack,
	}, tableRes)

	packPath := filepath.Join(t.TempDir(), "TablePatchPack_GroundGrid_13.zip")
	require.NoError(t, os.WriteFile(packPath, f.leadingZeroPayload, 0o600))
	matched, err := expectedPack.MatchesFile(packPath)
	require.NoError(t, err)
	assert.True(t, matched)

	require.NoError(t, os.WriteFile(packPath, append(f.leadingZeroPayload, 'x'), 0o600))
	matched, err = expectedPack.MatchesFile(packPath)
	require.NoError(t, err)
	assert.False(t, matched)
}

func TestJapanMediaFilterAndPatchPackCrcPresence(t *testing.T) {
	t.Parallel()

	f := newJapanFixture(t)
	ctx := context.Background()
	rel, err := newJapanTestClient(f.srv).Resolve(ctx, resourceapi.Target{})
	require.NoError(t, err)

	mediaRes, err := rel.ListResources(ctx, "MediaResources/**")
	require.NoError(t, err)
	assert.Equal(t, int32(1), f.tableCatalogCalls.Load())
	assert.Equal(t, int32(1), f.mediaCatalogCalls.Load())
	assert.Equal(t, int32(1), f.bundleInfoCalls.Load())
	assert.Equal(t, []resourceapi.Resource{
		{
			Path:          "MediaResources/media/audio/sound1.mp3",
			Size:          20,
			Hash:          "12345678",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
		{
			Path:          "MediaResources/media/image1.png",
			Size:          10,
			Hash:          "00000000",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
	}, mediaRes)

	// Omitted JSON Crc must leave Hash/HashAlgorithm empty; explicit Crc: 0 lists 00000000.
	bundleRes, err := rel.ListResources(ctx, "Android_PatchPack/**")
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Resource{
		{
			Path:          "Android_PatchPack/pack_omitted_crc",
			Size:          50,
			Hash:          "",
			HashAlgorithm: resourceapi.HashAlgorithmNone,
		},
		{
			Path:          "Android_PatchPack/pack_zero_crc",
			Size:          60,
			Hash:          "00000000",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
		{
			Path:          "Android_PatchPack/patchpack1",
			Size:          99,
			Hash:          "0a0b0c0d",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
	}, bundleRes)

	// GetCatalog(BundleDownloadInfo) JSON encoding remains unchanged (Crc: 0 preserved).
	cat, err := rel.GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
	require.NoError(t, err)
	assert.Equal(t, ".json", cat.Ext)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(cat.Data, &raw))
	packs, ok := raw["FullPatchPacks"].([]any)
	require.True(t, ok)
	require.Len(t, packs, 3)
	firstPack, ok := packs[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "pack_omitted_crc", firstPack["PackName"])
	assert.InDelta(t, float64(0), firstPack["Crc"], 0)
}

func TestJapanGetCatalogHTTPErrorsAndConcurrency(t *testing.T) {
	t.Parallel()

	f := newJapanFixture(t)
	ctx := context.Background()
	rel, err := newJapanTestClient(f.srv).Resolve(ctx, resourceapi.Target{})
	require.NoError(t, err)

	for _, ct := range []resourceapi.CatalogType{
		resourceapi.CatalogTypeTableBundle,
		resourceapi.CatalogTypeMediaResources,
		resourceapi.CatalogTypeBundleDownloadInfo,
	} {
		cat, catErr := rel.GetCatalog(ctx, ct)
		require.NoError(t, catErr, "catalog=%s", ct)
		assert.Equal(t, ct, cat.Type)
		assert.Equal(t, ".json", cat.Ext)
		assert.True(t, json.Valid(cat.Data), "catalog=%s", ct)
	}
	_, err = rel.GetCatalog(ctx, resourceapi.CatalogType("Unknown"))
	require.Error(t, err)

	for _, p := range []string{"TableBundles/blocked.zip", "TableBundles/missing.zip"} {
		rc, size, dlErr := rel.DownloadResource(ctx, p)
		assert.Nil(t, rc)
		assert.Zero(t, size)
		require.ErrorIs(t, dlErr, resourceapi.ErrResourceNotFound)
	}
	rc, size, err := rel.DownloadResource(ctx, "TableBundles/error.zip")
	assert.Nil(t, rc)
	assert.Zero(t, size)
	require.Error(t, err)
	require.NotErrorIs(t, err, resourceapi.ErrResourceNotFound)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			if workerErr := verifyJapanRootMotionDownload(ctx, rel); workerErr != nil {
				errs <- workerErr
			}
		})
	}
	wg.Wait()
	close(errs)
	for workerErr := range errs {
		require.NoError(t, workerErr)
	}
	assert.Equal(t, int32(1), f.resolveCalls.Load())
}

func verifyJapanRootMotionDownload(ctx context.Context, rel resourceapi.Release) error {
	r, sz, dlErr := rel.DownloadResource(ctx, "TableBundles/RootMotion.zip")
	if dlErr != nil {
		return dlErr
	}
	body, readErr := io.ReadAll(r)
	closeErr := r.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	if sz != int64(len("root-motion-bytes")) {
		return fmt.Errorf("size=%d, want 17", sz)
	}
	if string(body) != "root-motion-bytes" {
		return fmt.Errorf("body=%q, want %q", string(body), "root-motion-bytes")
	}
	return nil
}

func TestJapanParseTableCatalogArchives(t *testing.T) {
	t.Parallel()

	orig := provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"rootmotion.zip": {
				Path:     "RootMotion.zip",
				Bytes:    100,
				Crc:      0x01020304,
				Includes: []string{"rawdata/rootmotion/a.bytes"},
			},
			"rb_01_en0015_p01_d.zip": {
				Path:     "rb_01_EN0015_p01_d.zip",
				Bytes:    200,
				Crc:      0x007beaac,
				Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
			},
		},
		TablePatchPack: map[string]provider.JapanTablePatchPack{
			"TablePatchPack_GroundGrid_00.zip": {
				Name: "TablePatchPack_GroundGrid_00.zip",
				Size: 500,
				Crc:  0x11223344,
				BundleFiles: []provider.JapanTableBundle{{
					Path:  "rb_01_EN0015_p01_d.zip",
					Bytes: 200,
					Crc:   0x007beaac,
				}},
			},
		},
	}
	raw, err := memorypack.Serialize(&orig)
	require.NoError(t, err)

	parsed, err := provider.ParseJapanTableCatalog(raw)
	require.NoError(t, err)

	archives, err := parsed.Archives()
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Archive{
		{
			Name:     "RootMotion.zip",
			Size:     100,
			CRC32:    0x01020304,
			Includes: []string{"rawdata/rootmotion/a.bytes"},
		},
		{
			Name:  "TablePatchPack_GroundGrid_00.zip",
			Size:  500,
			CRC32: 0x11223344,
			Inner: []resourceapi.Archive{{
				Name:     "rb_01_EN0015_p01_d.zip",
				Size:     200,
				CRC32:    0x007beaac,
				Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
			}},
		},
		{
			Name:     "rb_01_EN0015_p01_d.zip",
			Size:     200,
			CRC32:    0x007beaac,
			Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
		},
	}, archives)
}

func TestJapanParseTableCatalogErrors(t *testing.T) {
	t.Parallel()

	_, err := provider.ParseJapanTableCatalog(nil)
	require.Error(t, err)

	_, err = provider.ParseJapanTableCatalog([]byte{0x02, 0x01})
	require.Error(t, err)

	_, err = (&provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"bad": {Path: "bad.zip", Bytes: 10, Crc: -1},
		},
	}).Archives()
	require.Error(t, err)

	_, err = (&provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"neg": {Path: "neg.zip", Bytes: -1, Crc: 1},
		},
	}).Archives()
	require.Error(t, err)
}
