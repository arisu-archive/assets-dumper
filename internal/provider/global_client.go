package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/Masterminds/semver/v3"
	"github.com/arisu-archive/memorypack-go/v2"
	"github.com/google/uuid"

	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

var (
	_ resourceapi.Client      = (*GlobalClient)(nil)
	_ resourceapi.Release     = (*GlobalRelease)(nil)
	_ resourceapi.DeltaSource = (*GlobalRelease)(nil)
	_ resourceapi.Delta       = (*GlobalDelta)(nil)
)

// GlobalClient is a stateless, concurrency-safe resourceapi.Client for Blue Archive Global.
type GlobalClient struct {
	httpClient *http.Client
	endpoints  GlobalEndpoints
}

// NewGlobalClient constructs a GlobalClient using hc (or a default HTTP client if nil)
// and endpoints (falling back to DefaultGlobalEndpoints for empty fields).
func NewGlobalClient(hc *http.Client, endpoints GlobalEndpoints) *GlobalClient {
	return &GlobalClient{
		httpClient: DefaultHTTPClient(hc),
		endpoints:  endpoints.withDefaults(),
	}
}

// Server returns resourceapi.ServerGlobal.
func (*GlobalClient) Server() resourceapi.Server {
	return resourceapi.ServerGlobal
}

// LatestVersion fetches the latest Global client build version without querying patch metadata.
func (c *GlobalClient) LatestVersion(ctx context.Context) (string, error) {
	version, err := FetchLatestVersion(ctx, c.httpClient, c.endpoints.GetVersionURL)
	if err != nil {
		return "", fmt.Errorf("get global latest version: %w", err)
	}
	return version, nil
}

// Resolve locks a Global build and patch version into an immutable GlobalRelease.
// Empty Target fields resolve to the latest published version/patch.
// When Target.PatchVersion is pinned and does not match the active server patch,
// Resolve fails closed with resourceapi.ErrPatchVersionNotFound before fetching manifests.
func (c *GlobalClient) Resolve(ctx context.Context, target resourceapi.Target) (resourceapi.Release, error) {
	pinnedPatch, hasPinnedPatch, err := parseOptionalGlobalPatchVersion(target.PatchVersion)
	if err != nil {
		return nil, err
	}

	buildVersion, buildNumber, err := c.resolveBuildVersion(ctx, target.Version)
	if err != nil {
		return nil, err
	}

	vcResp, err := c.versionCheck(ctx, buildVersion, buildNumber)
	if err != nil {
		return nil, err
	}

	if hasPinnedPatch && vcResp.Patch.PatchVersion != pinnedPatch {
		return nil, fmt.Errorf(
			"%w: requested %d, got %d",
			resourceapi.ErrPatchVersionNotFound,
			pinnedPatch,
			vcResp.Patch.PatchVersion,
		)
	}

	resourceURI, err := BaseDirURL(vcResp.Patch.ResourcePath)
	if err != nil {
		return nil, fmt.Errorf("parse global resource path: %w", err)
	}

	deltaKeys, deltas := collectGlobalDeltaMap(vcResp.Patch.BdiffPath)

	return &GlobalRelease{
		httpClient:   c.httpClient,
		endpoints:    c.endpoints,
		version:      buildVersion,
		patchVersion: strconv.FormatInt(vcResp.Patch.PatchVersion, 10),
		manifestURL:  vcResp.Patch.ResourcePath,
		resourceURI:  resourceURI,
		deltaKeys:    deltaKeys,
		deltas:       deltas,
	}, nil
}

func (c *GlobalClient) resolveBuildVersion(ctx context.Context, requested string) (string, uint64, error) {
	buildVersion := requested
	if buildVersion == "" {
		latest, err := c.LatestVersion(ctx)
		if err != nil {
			return "", 0, err
		}
		buildVersion = latest
	} else if err := ValidateBuildVersion(buildVersion); err != nil {
		return "", 0, fmt.Errorf("validate global build version: %w", err)
	}

	parsed, err := semver.NewVersion(buildVersion)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %s", resourceapi.ErrInvalidBuildVersion, buildVersion)
	}
	return buildVersion, parsed.Patch(), nil
}

func (c *GlobalClient) versionCheck(
	ctx context.Context,
	buildVersion string,
	buildNumber uint64,
) (*GlobalVersionCheckResponse, error) {
	body, err := PostJSON(ctx, c.httpClient, PostJSONRequest{
		URL: c.endpoints.VersionCheckURL,
		Headers: map[string]string{
			"Content-Type": "application/json; charset=utf-8",
			"User-Agent":   globalDefaultUserAgent,
		},
		Payload: map[string]any{
			"advertising_id":     uuid.New().String(),
			"country":            globalDefaultCountry,
			"curr_build_number":  buildNumber,
			"curr_build_version": buildVersion,
			"sdk_version":        globalSDKVersion,
			"curr_patch_version": globalDefaultPatchVersion,
			"language":           globalDefaultLanguage,
			"market_code":        globalMarketCodePlayStore,
			"market_game_id":     globalAppBundleID,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("global version-check: %w", err)
	}
	logging.FromContext(ctx).DebugContext(ctx, "global versionCheck", "bytes", len(body))

	var result GlobalVersionCheckResponse
	if unmarshalErr := json.Unmarshal(body, &result); unmarshalErr != nil {
		return nil, fmt.Errorf("unmarshal global version-check response: %w", unmarshalErr)
	}
	return &result, nil
}

// GlobalRelease is an immutable, concurrency-safe snapshot of a resolved Global release.
// It implements both resourceapi.Release and resourceapi.DeltaSource.
type GlobalRelease struct {
	httpClient   *http.Client
	endpoints    GlobalEndpoints
	version      string
	patchVersion string
	manifestURL  string
	resourceURI  string
	deltaKeys    []string
	deltas       map[string]string
}

// Server returns resourceapi.ServerGlobal.
func (*GlobalRelease) Server() resourceapi.Server {
	return resourceapi.ServerGlobal
}

// Version returns the resolved client build version.
func (r *GlobalRelease) Version() string {
	return r.version
}

// PatchVersion returns the resolved patch version string.
func (r *GlobalRelease) PatchVersion() string {
	return r.patchVersion
}

// ListResources returns resources from this release matching the doublestar glob filter.
func (r *GlobalRelease) ListResources(ctx context.Context, filter string) ([]resourceapi.Resource, error) {
	return listGlobalFromManifest(ctx, r.httpClient, r.manifestURL, filter)
}

// DownloadResource opens a stream for resourcePath under this release's resource URI.
func (r *GlobalRelease) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	fullURL := JoinResourceURL(r.resourceURI, resourcePath)
	logging.FromContext(ctx).DebugContext(ctx, "global DownloadResource", "url", fullURL)
	rc, size, err := GetStream(ctx, r.httpClient, fullURL, resourcePath)
	if err != nil {
		return nil, 0, fmt.Errorf("download global resource %s: %w", resourcePath, err)
	}
	return rc, size, nil
}

// DownloadApplication opens a stream for the client application package at this release's build version.
func (r *GlobalRelease) DownloadApplication(ctx context.Context) (io.ReadCloser, int64, error) {
	fullURL := fmt.Sprintf(r.endpoints.APKTemplateURL, r.version)
	logging.FromContext(ctx).DebugContext(ctx, "global DownloadApplication", "url", fullURL)
	rc, size, err := GetStream(ctx, r.httpClient, fullURL, fullURL)
	if err != nil {
		return nil, 0, fmt.Errorf("download global application: %w", err)
	}
	return rc, size, nil
}

// GetCatalog fetches and serializes the requested catalog bundle for this release.
func (r *GlobalRelease) GetCatalog(
	ctx context.Context,
	catalogType resourceapi.CatalogType,
) (resourceapi.Catalog, error) {
	switch catalogType {
	case resourceapi.CatalogTypeTableBundle:
		return r.getTableCatalog(ctx)
	case resourceapi.CatalogTypeMediaResources:
		return r.getMediaCatalog(ctx)
	case resourceapi.CatalogTypeBundleDownloadInfo:
		return r.getBundleDownloadInfo(ctx)
	default:
		return resourceapi.Catalog{}, fmt.Errorf("unknown catalog type: %s", catalogType)
	}
}

func (r *GlobalRelease) getTableCatalog(ctx context.Context) (resourceapi.Catalog, error) {
	raw, err := r.downloadBytes(ctx, globalTableCatalogPath)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("get global table catalog: %w", err)
	}
	parsed, err := ParseGlobalTableCatalog(raw)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("parse global table catalog: %w", err)
	}
	cat, err := MarshalJSONCatalog(resourceapi.CatalogTypeTableBundle, parsed)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("encode global table catalog: %w", err)
	}
	return cat, nil
}

func (r *GlobalRelease) getMediaCatalog(ctx context.Context) (resourceapi.Catalog, error) {
	raw, err := r.downloadBytes(ctx, globalMediaCatalogPath)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("get global media catalog: %w", err)
	}
	var mediaCatalog GlobalMediaCatalog
	if decodeErr := memorypack.Deserialize(raw, &mediaCatalog); decodeErr != nil {
		return resourceapi.Catalog{}, fmt.Errorf("unmarshal global media catalog: %w", decodeErr)
	}
	cat, err := MarshalJSONCatalog(resourceapi.CatalogTypeMediaResources, &mediaCatalog)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("encode global media catalog: %w", err)
	}
	return cat, nil
}

func (r *GlobalRelease) getBundleDownloadInfo(ctx context.Context) (resourceapi.Catalog, error) {
	manifest, err := fetchGlobalManifest(ctx, r.httpClient, r.manifestURL)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("get global resource manifest: %w", err)
	}

	entry, found := findGlobalBundleCatalogEntry(manifest.Resources)
	if !found {
		return resourceapi.Catalog{}, fmt.Errorf(
			"bundle download info catalog not declared in manifest: %w",
			resourceapi.ErrResourceNotFound,
		)
	}

	data, err := r.downloadBytes(ctx, entry.resource.ResourcePath)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("get global bundle download info: %w", err)
	}

	if entry.isBinary {
		if verifyErr := verifyGlobalManifestResource(entry.resource, data); verifyErr != nil {
			return resourceapi.Catalog{}, fmt.Errorf("verify global bundle download info: %w", verifyErr)
		}
		return resourceapi.Catalog{
			Type: resourceapi.CatalogTypeBundleDownloadInfo,
			Ext:  ".bytes",
			Data: data,
		}, nil
	}

	var decoded any
	if decodeErr := json.Unmarshal(data, &decoded); decodeErr != nil {
		return resourceapi.Catalog{}, fmt.Errorf("unmarshal global bundle download info: %w", decodeErr)
	}
	cat, err := MarshalJSONCatalog(resourceapi.CatalogTypeBundleDownloadInfo, &decoded)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("encode global bundle download info: %w", err)
	}
	return cat, nil
}

func (r *GlobalRelease) downloadBytes(ctx context.Context, resourcePath string) ([]byte, error) {
	fullURL := JoinResourceURL(r.resourceURI, resourcePath)
	body, err := GetBytes(ctx, r.httpClient, fullURL, resourcePath)
	if err != nil {
		return nil, fmt.Errorf("download global resource %s: %w", resourcePath, err)
	}
	return body, nil
}

// AvailableFromPatches returns a sorted defensive copy of source patch versions
// available to upgrade into this release.
func (r *GlobalRelease) AvailableFromPatches() []string {
	return slices.Clone(r.deltaKeys)
}

// Delta returns an immutable differential patch view upgrading from fromPatch
// into this release. An empty fromPatch selects the lexicographically first
// available non-empty source patch.
func (r *GlobalRelease) Delta(fromPatch string) (resourceapi.Delta, error) {
	selectedKey := fromPatch
	if selectedKey == "" {
		if len(r.deltaKeys) == 0 {
			return nil, resourceapi.ErrPatchVersionNotFound
		}
		selectedKey = r.deltaKeys[0]
	} else if _, err := parsePositiveGlobalPatchVersion(selectedKey); err != nil {
		return nil, err
	}

	manifestURL, ok := r.deltas[selectedKey]
	if !ok {
		return nil, fmt.Errorf("%w: from patch %s", resourceapi.ErrPatchVersionNotFound, selectedKey)
	}

	baseURI, err := BaseDirURL(manifestURL)
	if err != nil {
		return nil, fmt.Errorf("parse delta manifest URL for patch %s: %w", selectedKey, err)
	}

	return &GlobalDelta{
		httpClient:  r.httpClient,
		fromPatch:   selectedKey,
		toPatch:     r.patchVersion,
		manifestURL: manifestURL,
		baseURI:     baseURI,
	}, nil
}

// GlobalDelta is an immutable, concurrency-safe differential patch view for Global.
type GlobalDelta struct {
	httpClient  *http.Client
	fromPatch   string
	toPatch     string
	manifestURL string
	baseURI     string
}

// FromPatch returns the source patch version this delta upgrades from.
func (d *GlobalDelta) FromPatch() string {
	return d.fromPatch
}

// ToPatch returns the target Release patch version this delta upgrades to.
func (d *GlobalDelta) ToPatch() string {
	return d.toPatch
}

// ListResources returns delta resources matching the doublestar glob filter.
func (d *GlobalDelta) ListResources(ctx context.Context, filter string) ([]resourceapi.Resource, error) {
	return listGlobalFromManifest(ctx, d.httpClient, d.manifestURL, filter)
}

// DownloadResource opens a stream for resourcePath under this delta's base URI.
func (d *GlobalDelta) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	fullURL := JoinResourceURL(d.baseURI, resourcePath)
	logging.FromContext(ctx).DebugContext(
		ctx,
		"global Delta.DownloadResource",
		"fromPatch", d.fromPatch,
		"url", fullURL,
	)
	rc, size, err := GetStream(ctx, d.httpClient, fullURL, resourcePath)
	if err != nil {
		return nil, 0, fmt.Errorf("download global delta resource %s: %w", resourcePath, err)
	}
	return rc, size, nil
}

func fetchGlobalManifest(ctx context.Context, hc *http.Client, manifestURL string) (*GlobalResourceData, error) {
	body, err := GetBytes(ctx, hc, manifestURL, manifestURL)
	if err != nil {
		return nil, fmt.Errorf("fetch global manifest: %w", err)
	}
	logging.FromContext(ctx).DebugContext(ctx, "global manifest", "bytes", len(body))

	var result GlobalResourceData
	if unmarshalErr := json.Unmarshal(body, &result); unmarshalErr != nil {
		return nil, fmt.Errorf("unmarshal global manifest: %w", unmarshalErr)
	}
	return &result, nil
}

func listGlobalFromManifest(
	ctx context.Context,
	hc *http.Client,
	manifestURL string,
	filter string,
) ([]resourceapi.Resource, error) {
	if err := ValidateGlob(filter); err != nil {
		return nil, fmt.Errorf("validate global filter: %w", err)
	}

	manifest, err := fetchGlobalManifest(ctx, hc, manifestURL)
	if err != nil {
		return nil, err
	}

	all := make([]resourceapi.Resource, 0, len(manifest.Resources))
	for _, entry := range manifest.Resources {
		algo := resourceapi.HashAlgorithmNone
		if entry.ResourceHash != "" {
			algo = resourceapi.HashAlgorithmMD5
		}
		all = append(all, resourceapi.Resource{
			Path:          NormalizeSlashPath(entry.ResourcePath),
			Size:          entry.ResourceSize,
			Hash:          entry.ResourceHash,
			HashAlgorithm: algo,
		})
	}

	filtered, err := FilterResources(all, filter)
	if err != nil {
		return nil, fmt.Errorf("filter global resources: %w", err)
	}
	return filtered, nil
}

func parseOptionalGlobalPatchVersion(raw string) (int64, bool, error) {
	if raw == "" {
		return 0, false, nil
	}
	v, err := parsePositiveGlobalPatchVersion(raw)
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}

func parsePositiveGlobalPatchVersion(raw string) (int64, error) {
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%w: %q", resourceapi.ErrInvalidPatchVersion, raw)
	}
	return v, nil
}

func collectGlobalDeltaMap(bdiffPaths []map[string]string) ([]string, map[string]string) {
	deltas := make(map[string]string)
	for _, patchMap := range bdiffPaths {
		if len(patchMap) == 0 {
			continue
		}
		for key, patchURL := range patchMap {
			if patchURL == "" {
				continue
			}
			if _, err := parsePositiveGlobalPatchVersion(key); err != nil {
				continue
			}
			if _, exists := deltas[key]; !exists {
				deltas[key] = patchURL
			}
		}
	}
	if len(deltas) == 0 {
		return nil, nil
	}
	return sortedMapKeys(deltas), deltas
}
