package provider_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

func newGlobalTestClient(srv *httptest.Server) *provider.GlobalClient {
	return provider.NewGlobalClient(srv.Client(), provider.GlobalEndpoints{
		APKTemplateURL:  srv.URL + "/apk/%s/output.xapk",
		GetVersionURL:   srv.URL + "/version.txt",
		VersionCheckURL: srv.URL + "/patch/v1.1/version-check",
	})
}

func TestGlobalLatestVersion(t *testing.T) {
	t.Parallel()

	t.Run("retrieves latest build version with GET and without calling version-check", func(t *testing.T) {
		t.Parallel()
		var vcCalls, verCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version.txt":
				verCalls.Add(1)
				_, _ = io.WriteString(w, " 1.2.3\n")
			case r.URL.Path == "/patch/v1.1/version-check":
				vcCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}))
		defer srv.Close()

		c := newGlobalTestClient(srv)
		assert.Equal(t, resourceapi.ServerGlobal, c.Server())

		ver, err := c.LatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "1.2.3", ver)
		assert.Equal(t, int32(1), verCalls.Load())
		assert.Zero(t, vcCalls.Load())
	})

	t.Run("rejects HTTP 500 with HTTPStatusError", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		_, err := newGlobalTestClient(srv).LatestVersion(context.Background())
		require.Error(t, err)
		var httpErr *resourceapi.HTTPStatusError
		require.ErrorAs(t, err, &httpErr)
		assert.Equal(t, http.StatusInternalServerError, httpErr.StatusCode)
	})
}

func TestGlobalResolveInvalidInputs(t *testing.T) {
	t.Parallel()

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reqCount.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := newGlobalTestClient(srv)
	ctx := context.Background()

	for _, badPatch := range []string{"not-a-number", "-5", "0", "12.3"} {
		rel, err := c.Resolve(ctx, resourceapi.Target{Version: "1.2.3", PatchVersion: badPatch})
		assert.Nil(t, rel)
		require.ErrorIs(t, err, resourceapi.ErrInvalidPatchVersion, "patch=%q", badPatch)
	}

	for _, badVer := range []string{"invalid", "1", "1.2.3.4"} {
		rel, err := c.Resolve(ctx, resourceapi.Target{Version: badVer})
		assert.Nil(t, rel)
		require.ErrorIs(t, err, resourceapi.ErrInvalidBuildVersion, "version=%q", badVer)
	}

	assert.Zero(t, reqCount.Load())
}

func TestGlobalResolvePinnedPatchDriftGuard(t *testing.T) {
	t.Parallel()

	var nonVCCalls, iconCalls, vcCalls atomic.Int32
	var activePatch atomic.Int64
	activePatch.Store(124)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/patch/v1.1/version-check" {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			vcCalls.Add(1)
			p := activePatch.Load()
			_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: provider.GlobalPatch{
					PatchVersion: p,
					ResourcePath: fmt.Sprintf("%s/v%d/resources.json", srv.URL, p),
				},
			})
			return
		}
		nonVCCalls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v123/images/icon1.png" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		iconCalls.Add(1)
		_, _ = io.WriteString(w, "recovered resource data")
	}))
	defer srv.Close()

	c := newGlobalTestClient(srv)
	ctx := context.Background()

	rel, err := c.Resolve(ctx, resourceapi.Target{Version: "1.2.3", PatchVersion: "123"})
	assert.Nil(t, rel)
	require.ErrorIs(t, err, resourceapi.ErrPatchVersionNotFound)
	assert.Contains(t, err.Error(), "requested 123, got 124")
	assert.Equal(t, int32(1), vcCalls.Load())
	assert.Zero(t, nonVCCalls.Load())

	activePatch.Store(123)
	rel, err = c.Resolve(ctx, resourceapi.Target{Version: "1.2.3", PatchVersion: "123"})
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", rel.Version())
	assert.Equal(t, "123", rel.PatchVersion())

	rc, size, err := rel.DownloadResource(ctx, "images/icon1.png")
	require.NoError(t, err)
	defer rc.Close()
	body, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, int64(len(body)), size)
	assert.Equal(t, "recovered resource data", string(body))
	assert.Equal(t, int32(2), vcCalls.Load())
	assert.Equal(t, int32(1), nonVCCalls.Load())
	assert.Equal(t, int32(1), iconCalls.Load())
}

func TestGlobalResolveRejectsNon200VersionCheck(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusAccepted, http.StatusPartialContent} {
		var vcCalls, manifestCalls atomic.Int32
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/patch/v1.1/version-check" {
				vcCalls.Add(1)
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
					Patch: provider.GlobalPatch{
						PatchVersion: 123,
						ResourcePath: srv.URL + "/v123/resources.json",
					},
				})
				return
			}
			manifestCalls.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}))

		_, err := newGlobalTestClient(srv).Resolve(context.Background(), resourceapi.Target{Version: "1.2.3"})
		srv.Close()
		var httpErr *resourceapi.HTTPStatusError
		require.ErrorAs(t, err, &httpErr)
		assert.Equal(t, status, httpErr.StatusCode)
		assert.Equal(t, int32(1), vcCalls.Load())
		assert.Zero(t, manifestCalls.Load())
	}
}

type globalServerCounters struct {
	versionCalls       atomic.Int32
	versionCheckCalls  atomic.Int32
	fullManifestCalls  atomic.Int32
	deltaManifestCalls atomic.Int32
}

func newGlobalConcurrencyTestServer(counts *globalServerCounters) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/version.txt":
			counts.versionCalls.Add(1)
			_, _ = io.WriteString(w, "1.2.3")
		case r.Method == http.MethodPost && r.URL.Path == "/patch/v1.1/version-check":
			counts.versionCheckCalls.Add(1)
			_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: provider.GlobalPatch{
					PatchVersion: 300,
					ResourcePath: srv.URL + "/v300/resources.json",
					BdiffPath: []map[string]string{
						{},
						{
							"0":   srv.URL + "/d0/bdiff.json",
							"-5":  srv.URL + "/dneg/bdiff.json",
							"abc": srv.URL + "/dabc/bdiff.json",
							"200": srv.URL + "/d200/bdiff.json",
							"100": srv.URL + "/d100/bdiff.json",
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v300/resources.json":
			counts.fullManifestCalls.Add(1)
			_ = json.NewEncoder(w).Encode(provider.GlobalResourceData{
				Resources: []provider.GlobalResource{
					{ResourcePath: "images/fresh.png", ResourceSize: 9, ResourceHash: "deadbeef"},
					{ResourcePath: "images/icon2.png", ResourceSize: 200, ResourceHash: "cafebabe"},
					{ResourcePath: "audio/bgm.mp3", ResourceSize: 4, ResourceHash: ""},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/d100/bdiff.json":
			counts.deltaManifestCalls.Add(1)
			_ = json.NewEncoder(w).Encode(provider.GlobalResourceData{
				Resources: []provider.GlobalResource{
					{ResourcePath: "images/delta.bin", ResourceSize: 9, ResourceHash: "11111111"},
					{ResourcePath: "audio/ignored.mp3", ResourceSize: 20, ResourceHash: "99999999"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/d200/bdiff.json":
			counts.deltaManifestCalls.Add(1)
			_ = json.NewEncoder(w).Encode(provider.GlobalResourceData{
				Resources: []provider.GlobalResource{
					{ResourcePath: "images/delta.bin", ResourceSize: 9, ResourceHash: "22222222"},
					{ResourcePath: "audio/ignored.mp3", ResourceSize: 20, ResourceHash: "88888888"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v300/images/fresh.png":
			_, _ = io.WriteString(w, "fresh-300")
		case r.Method == http.MethodGet && r.URL.Path == "/d100/images/delta.bin":
			_, _ = io.WriteString(w, "delta-100")
		case r.Method == http.MethodGet && r.URL.Path == "/d200/images/delta.bin":
			_, _ = io.WriteString(w, "delta-200")
		case r.Method == http.MethodGet && r.URL.Path == "/apk/1.2.3/output.xapk":
			_, _ = io.WriteString(w, "apk-bytes")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv
}

func runGlobalDeltaWorker(ctx context.Context, rel resourceapi.Release, ds resourceapi.DeltaSource, id int) error {
	from, wantPayload, wantHash := "100", "delta-100", "11111111"
	if id%2 == 1 {
		from, wantPayload, wantHash = "200", "delta-200", "22222222"
	}

	delta, err := ds.Delta(from)
	if err != nil {
		return err
	}
	listed, err := delta.ListResources(ctx, "images/**")
	if err != nil {
		return err
	}
	want := []resourceapi.Resource{{
		Path:          "images/delta.bin",
		Size:          9,
		Hash:          wantHash,
		HashAlgorithm: resourceapi.HashAlgorithmMD5,
	}}
	if len(listed) != 1 || listed[0] != want[0] {
		return fmt.Errorf("worker %d: got delta list %+v, want %+v", id, listed, want)
	}
	if streamErr := assertStreamWithSize(ctx, delta, "images/delta.bin", wantPayload); streamErr != nil {
		return fmt.Errorf("worker %d (from=%s): %w", id, from, streamErr)
	}
	return assertStreamWithSize(ctx, rel, "images/fresh.png", "fresh-300")
}

func assertStreamWithSize(ctx context.Context, src resourceapi.ResourceSource, p, want string) error {
	rc, size, err := src.DownloadResource(ctx, p)
	if err != nil {
		return err
	}
	defer rc.Close()
	if size != int64(len(want)) {
		return fmt.Errorf("size=%d, want %d", size, len(want))
	}
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	if string(data) != want {
		return fmt.Errorf("got %q, want %q", string(data), want)
	}
	return nil
}

func TestGlobalDeltaSelectionAndFilters(t *testing.T) {
	t.Parallel()

	var counts globalServerCounters
	srv := newGlobalConcurrencyTestServer(&counts)
	defer srv.Close()

	ctx := context.Background()
	rel, err := newGlobalTestClient(srv).Resolve(ctx, resourceapi.Target{})
	require.NoError(t, err)
	assert.Equal(t, resourceapi.ServerGlobal, rel.Server())
	assert.Equal(t, "1.2.3", rel.Version())
	assert.Equal(t, "300", rel.PatchVersion())
	assert.Equal(t, int32(1), counts.versionCalls.Load())
	assert.Equal(t, int32(1), counts.versionCheckCalls.Load())

	ds, ok := rel.(resourceapi.DeltaSource)
	require.True(t, ok, "Global Release must implement DeltaSource")
	// Invalid keys ("0", "-5", "abc") must be filtered out; only valid keys advertised.
	assert.Equal(t, []string{"100", "200"}, ds.AvailableFromPatches())
	avail := ds.AvailableFromPatches()
	avail[0] = "999"
	assert.Equal(t, []string{"100", "200"}, ds.AvailableFromPatches())

	// Every advertised key is explicitly selectable; invalid/missing keys return errors.
	for _, key := range ds.AvailableFromPatches() {
		d, dErr := ds.Delta(key)
		require.NoError(t, dErr)
		assert.Equal(t, key, d.FromPatch())
	}
	_, err = ds.Delta("0")
	require.ErrorIs(t, err, resourceapi.ErrInvalidPatchVersion)
	_, err = ds.Delta("not-int")
	require.ErrorIs(t, err, resourceapi.ErrInvalidPatchVersion)
	_, err = ds.Delta("999")
	require.ErrorIs(t, err, resourceapi.ErrPatchVersionNotFound)

	// Default delta skips leading empty map and invalid keys, picking "100".
	defaultDelta, err := ds.Delta("")
	require.NoError(t, err)
	assert.Equal(t, "100", defaultDelta.FromPatch())
	assert.Equal(t, "300", defaultDelta.ToPatch())

	// Invalid delta glob must fail with zero HTTP requests.
	_, err = defaultDelta.ListResources(ctx, "[invalid")
	require.ErrorIs(t, err, doublestar.ErrBadPattern)
	assert.Zero(t, counts.deltaManifestCalls.Load())

	// Default delta filters out nonmatching audio/ignored.mp3 and returns exact entry + sized stream.
	deltaList, err := defaultDelta.ListResources(ctx, "images/**")
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Resource{{
		Path:          "images/delta.bin",
		Size:          9,
		Hash:          "11111111",
		HashAlgorithm: resourceapi.HashAlgorithmMD5,
	}}, deltaList)
	require.NoError(t, assertStreamWithSize(ctx, defaultDelta, "images/delta.bin", "delta-100"))

	// Full release glob filters out audio/bgm.mp3; "**" includes all with MD5 only on non-empty hash.
	imagesOnly, err := rel.ListResources(ctx, "images/**")
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Resource{
		{Path: "images/fresh.png", Size: 9, Hash: "deadbeef", HashAlgorithm: resourceapi.HashAlgorithmMD5},
		{Path: "images/icon2.png", Size: 200, Hash: "cafebabe", HashAlgorithm: resourceapi.HashAlgorithmMD5},
	}, imagesOnly)
	all, err := rel.ListResources(ctx, "**")
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Resource{
		{Path: "audio/bgm.mp3", Size: 4, Hash: "", HashAlgorithm: resourceapi.HashAlgorithmNone},
		{Path: "images/fresh.png", Size: 9, Hash: "deadbeef", HashAlgorithm: resourceapi.HashAlgorithmMD5},
		{Path: "images/icon2.png", Size: 200, Hash: "cafebabe", HashAlgorithm: resourceapi.HashAlgorithmMD5},
	}, all)
	assert.Equal(t, int32(2), counts.fullManifestCalls.Load())
}

func TestGlobalReleaseAndDeltaConcurrency(t *testing.T) {
	t.Parallel()

	var counts globalServerCounters
	srv := newGlobalConcurrencyTestServer(&counts)
	defer srv.Close()

	ctx := context.Background()
	rel, err := newGlobalTestClient(srv).Resolve(ctx, resourceapi.Target{})
	require.NoError(t, err)
	ds, ok := rel.(resourceapi.DeltaSource)
	require.True(t, ok)

	const workers = 64
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Go(func() {
			if workerErr := runGlobalDeltaWorker(ctx, rel, ds, i); workerErr != nil {
				errs <- workerErr
			}
		})
	}
	wg.Wait()
	close(errs)
	for workerErr := range errs {
		require.NoError(t, workerErr)
	}

	assert.Equal(t, int32(1), counts.versionCheckCalls.Load())
	assert.Equal(t, int32(workers), counts.deltaManifestCalls.Load())

	apkRC, apkSize, err := rel.DownloadApplication(ctx)
	require.NoError(t, err)
	defer apkRC.Close()
	apkBody, err := io.ReadAll(apkRC)
	require.NoError(t, err)
	assert.Equal(t, int64(9), apkSize)
	assert.Equal(t, "apk-bytes", string(apkBody))
}

func TestGlobalEmptyBdiffAndHTTPErrorsAndGlob(t *testing.T) {
	t.Parallel()

	var manifestCalls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/patch/v1.1/version-check":
			_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
				Patch: provider.GlobalPatch{
					PatchVersion: 123,
					ResourcePath: srv.URL + "/v123/resources.json",
					BdiffPath:    nil,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v123/resources.json":
			manifestCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodGet && r.URL.Path == "/v123/missing.zip":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/v123/broken.zip":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	rel, err := newGlobalTestClient(srv).Resolve(ctx, resourceapi.Target{Version: "1.2.3"})
	require.NoError(t, err)

	ds, ok := rel.(resourceapi.DeltaSource)
	require.True(t, ok)
	assert.Empty(t, ds.AvailableFromPatches())
	_, err = ds.Delta("")
	require.ErrorIs(t, err, resourceapi.ErrPatchVersionNotFound)

	_, err = rel.ListResources(ctx, "[invalid")
	require.ErrorIs(t, err, doublestar.ErrBadPattern)
	assert.Zero(t, manifestCalls.Load())

	for _, p := range []string{"missing.zip", "gone.zip"} {
		rc, size, dlErr := rel.DownloadResource(ctx, p)
		assert.Nil(t, rc)
		assert.Zero(t, size)
		require.ErrorIs(t, dlErr, resourceapi.ErrResourceNotFound)
	}

	rc, size, err := rel.DownloadResource(ctx, "broken.zip")
	assert.Nil(t, rc)
	assert.Zero(t, size)
	require.Error(t, err)
	require.NotErrorIs(t, err, resourceapi.ErrResourceNotFound)
	var httpErr *resourceapi.HTTPStatusError
	require.ErrorAs(t, err, &httpErr)
	assert.True(t, httpErr.Retryable())
}

func TestGlobalGetCatalogTableAndMedia(t *testing.T) {
	t.Parallel()

	tableRaw, err := memorypack.Serialize(&provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"hod.zip": {
				Path:     "hod.zip",
				Crc:      0x00abcdef,
				Includes: []string{"rawdata/ground/grid/hod.bytes"},
			},
		},
	})
	require.NoError(t, err)
	mediaRaw, err := memorypack.Serialize(&provider.GlobalMediaCatalog{
		MediaBundles: map[string]provider.GlobalMediaBundle{
			"bgm": {Path: "audio/bgm.ogg", MediaType: provider.GlobalMediaTypeAudio},
		},
	})
	require.NoError(t, err)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/patch/v1.1/version-check":
			_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
				Patch: provider.GlobalPatch{
					PatchVersion: 123,
					ResourcePath: srv.URL + "/v123/resources.json",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v123/Catalog/TableBundles/TableCatalog.bytes":
			_, _ = w.Write(tableRaw)
		case r.Method == http.MethodGet && r.URL.Path == "/v123/Catalog/MediaResources/MediaCatalog.bytes":
			_, _ = w.Write(mediaRaw)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	rel, err := newGlobalTestClient(srv).Resolve(ctx, resourceapi.Target{Version: "1.2.3"})
	require.NoError(t, err)

	tableCat, err := rel.GetCatalog(ctx, resourceapi.CatalogTypeTableBundle)
	require.NoError(t, err)
	assert.Equal(t, resourceapi.CatalogTypeTableBundle, tableCat.Type)
	assert.Equal(t, ".json", tableCat.Ext)
	var decodedTable provider.GlobalTableCatalog
	require.NoError(t, json.Unmarshal(tableCat.Data, &decodedTable))
	assert.Equal(t, "hod.zip", decodedTable.TableBundles["hod.zip"].Path)

	mediaCat, err := rel.GetCatalog(ctx, resourceapi.CatalogTypeMediaResources)
	require.NoError(t, err)
	assert.Equal(t, resourceapi.CatalogTypeMediaResources, mediaCat.Type)
	assert.Equal(t, ".json", mediaCat.Ext)
	var decodedMedia provider.GlobalMediaCatalog
	require.NoError(t, json.Unmarshal(mediaCat.Data, &decodedMedia))
	assert.Equal(t, "audio/bgm.ogg", decodedMedia.MediaBundles["bgm"].Path)

	_, err = rel.GetCatalog(ctx, resourceapi.CatalogType("Bogus"))
	require.Error(t, err)
}

type globalBundleCatalogCase struct {
	name        string
	manifest    []provider.GlobalResource
	servePath   string
	serveBody   []byte
	wantExt     string
	wantErrSub  string
	wantErrIs   error
	checkResult func(t *testing.T, cat resourceapi.Catalog)
}

func runGlobalBundleCatalogCase(t *testing.T, tc globalBundleCatalogCase) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/patch/v1.1/version-check":
			_ = json.NewEncoder(w).Encode(provider.GlobalVersionCheckResponse{
				Patch: provider.GlobalPatch{
					PatchVersion: 1823,
					ResourcePath: srv.URL + "/v1823/resource_data.json",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1823/resource_data.json":
			_ = json.NewEncoder(w).Encode(provider.GlobalResourceData{Resources: tc.manifest})
		case r.Method == http.MethodGet && r.URL.Path == tc.servePath:
			_, _ = w.Write(tc.serveBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	rel, err := newGlobalTestClient(srv).Resolve(ctx, resourceapi.Target{Version: "1.96.484093"})
	require.NoError(t, err)

	cat, err := rel.GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
	if tc.wantErrIs != nil {
		require.ErrorIs(t, err, tc.wantErrIs)
		return
	}
	if tc.wantErrSub != "" {
		require.Error(t, err)
		assert.Contains(t, err.Error(), tc.wantErrSub)
		return
	}
	require.NoError(t, err)
	assert.Equal(t, resourceapi.CatalogTypeBundleDownloadInfo, cat.Type)
	assert.Equal(t, tc.wantExt, cat.Ext)
	if tc.checkResult != nil {
		tc.checkResult(t, cat)
	}
}

func TestGlobalGetCatalogBundleDownloadInfo(t *testing.T) {
	t.Parallel()

	payload := []byte("binary-addressables-catalog-bytes")
	sum := md5.Sum(payload)
	expectedMD5 := hex.EncodeToString(sum[:])

	cases := []globalBundleCatalogCase{
		{
			name: "valid bytes catalog",
			manifest: []provider.GlobalResource{{
				ResourcePath: "Catalog/Android/catalog_Android.bytes",
				ResourceSize: int64(len(payload)),
				ResourceHash: expectedMD5,
			}},
			servePath: "/v1823/Catalog/Android/catalog_Android.bytes",
			serveBody: payload,
			wantExt:   ".bytes",
			checkResult: func(t *testing.T, cat resourceapi.Catalog) {
				t.Helper()
				assert.Equal(t, payload, cat.Data)
			},
		},
		{
			name: "size mismatch rejected",
			manifest: []provider.GlobalResource{{
				ResourcePath: "Catalog/Android/catalog_Android.bytes",
				ResourceSize: int64(len(payload) + 10),
				ResourceHash: expectedMD5,
			}},
			servePath:  "/v1823/Catalog/Android/catalog_Android.bytes",
			serveBody:  payload,
			wantErrSub: "size mismatch",
		},
		{
			name: "md5 mismatch rejected",
			manifest: []provider.GlobalResource{{
				ResourcePath: "Catalog/Android/catalog_Android.bytes",
				ResourceSize: int64(len(payload)),
				ResourceHash: "00000000000000000000000000000000",
			}},
			servePath:  "/v1823/Catalog/Android/catalog_Android.bytes",
			serveBody:  payload,
			wantErrSub: "md5 mismatch",
		},
		{
			name: "json fallback",
			manifest: []provider.GlobalResource{{
				ResourcePath: "Catalog/Android/catalog_Android.json",
				ResourceSize: 51,
			}},
			servePath: "/v1823/Catalog/Android/catalog_Android.json",
			serveBody: []byte(`{"m_LocatorId":"AddressablesMainContentCatalog"}`),
			wantExt:   ".json",
			checkResult: func(t *testing.T, cat resourceapi.Catalog) {
				t.Helper()
				var m map[string]any
				require.NoError(t, json.Unmarshal(cat.Data, &m))
				assert.Equal(t, "AddressablesMainContentCatalog", m["m_LocatorId"])
			},
		},
		{
			name:      "missing bundle catalog returns ErrResourceNotFound",
			manifest:  []provider.GlobalResource{{ResourcePath: "Preload/TableBundles/Excel.zip", ResourceSize: 10}},
			wantErrIs: resourceapi.ErrResourceNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runGlobalBundleCatalogCase(t, tc)
		})
	}
}

func TestGlobalTableCatalogWireOrder(t *testing.T) {
	t.Parallel()

	type wireBundle struct {
		Field0Path       string
		Field1Crc        int64
		Field2IsPrologue bool
		Field3Includes   []string
	}
	type wireCatalog struct {
		TableBundles map[string]wireBundle
		Catalog      map[string]wireBundle
	}

	raw, err := memorypack.Serialize(&wireCatalog{
		TableBundles: map[string]wireBundle{
			"hod.zip": {
				Field0Path:       "hod.zip",
				Field1Crc:        0x007beaac,
				Field2IsPrologue: true,
				Field3Includes:   []string{"rawdata/ground/grid/hod.bytes"},
			},
		},
		Catalog: map[string]wireBundle{},
	})
	require.NoError(t, err)

	parsed, err := provider.ParseGlobalTableCatalog(raw)
	require.NoError(t, err)
	bundle := parsed.TableBundles["hod.zip"]
	assert.Equal(t, "hod.zip", bundle.Path)
	assert.Equal(t, int64(0x007beaac), bundle.Crc)
	assert.True(t, bundle.IsPrologue)
	assert.Equal(t, []string{"rawdata/ground/grid/hod.bytes"}, bundle.Includes)

	archives, err := parsed.Archives()
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Archive{{
		Name:     "hod.zip",
		CRC32:    0x007beaac,
		Includes: []string{"rawdata/ground/grid/hod.bytes"},
	}}, archives)
}

func TestGlobalTableCatalogValidationAndDuplicates(t *testing.T) {
	t.Parallel()

	_, err := provider.ParseGlobalTableCatalog(nil)
	require.Error(t, err)

	_, err = provider.ParseGlobalTableCatalog([]byte{0x02, 0x01})
	require.Error(t, err)

	_, err = (&provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"bad.zip": {Path: "bad.zip", Crc: -5},
		},
	}).Archives()
	require.Error(t, err)

	identical := &provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"hod": {Path: "hod.zip", Crc: 0x007beaac, Includes: []string{"rawdata/ground/grid/hod.bytes"}},
		},
		Catalog: map[string]provider.GlobalTableBundle{
			"hod_alias": {Path: "hod.zip", Crc: 0x007beaac, Includes: []string{"rawdata/ground/grid/hod.bytes"}},
		},
	}
	archives, err := identical.Archives()
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Archive{{
		Name:     "hod.zip",
		CRC32:    0x007beaac,
		Includes: []string{"rawdata/ground/grid/hod.bytes"},
	}}, archives)

	conflictCRC := &provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"hod": {Path: "hod.zip", Crc: 0x007beaac, Includes: []string{"rawdata/ground/grid/hod.bytes"}},
		},
		Catalog: map[string]provider.GlobalTableBundle{
			"hod_conflict": {Path: "hod.zip", Crc: 0xdeadbeef, Includes: []string{"rawdata/ground/grid/hod.bytes"}},
		},
	}
	_, err = conflictCRC.Archives()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conflicting duplicate")

	conflictIncludes := &provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"a": {Path: "hod.zip", Crc: 0x007beaac, Includes: []string{"rawdata/ground/grid/hod.bytes"}},
			"b": {Path: "hod.zip", Crc: 0x007beaac, Includes: []string{"rawdata/ground/stage/bytes/hod.bytes"}},
		},
	}
	_, err = conflictIncludes.Archives()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conflicting duplicate")
}
