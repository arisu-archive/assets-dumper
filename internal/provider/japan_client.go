package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"unicode"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

var (
	_ resourceapi.Client  = (*JapanClient)(nil)
	_ resourceapi.Release = (*JapanRelease)(nil)
)

// JapanClient is a stateless, concurrency-safe resourceapi.Client for Blue Archive Japan.
type JapanClient struct {
	httpClient *http.Client
	endpoints  JapanEndpoints
}

// NewJapanClient constructs a JapanClient using hc (or a default HTTP client if nil)
// and endpoints (falling back to DefaultJapanEndpoints for empty fields).
func NewJapanClient(hc *http.Client, endpoints JapanEndpoints) *JapanClient {
	return &JapanClient{
		httpClient: DefaultHTTPClient(hc),
		endpoints:  endpoints.withDefaults(),
	}
}

// Server returns resourceapi.ServerJapan.
func (*JapanClient) Server() resourceapi.Server {
	return resourceapi.ServerJapan
}

// LatestVersion fetches the latest Japan client build version without querying patch metadata.
func (c *JapanClient) LatestVersion(ctx context.Context) (string, error) {
	version, err := FetchLatestVersion(ctx, c.httpClient, c.endpoints.GetClientVersionURL)
	if err != nil {
		return "", fmt.Errorf("get japan latest version: %w", err)
	}
	return version, nil
}

// Resolve locks a Japan build and patch version into an immutable JapanRelease.
// Empty Target fields resolve to the latest published version/patch.
// Japan releases do not implement resourceapi.DeltaSource.
func (c *JapanClient) Resolve(ctx context.Context, target resourceapi.Target) (resourceapi.Release, error) {
	if target.PatchVersion != "" {
		if err := validateJapanPatchVersion(target.PatchVersion); err != nil {
			return nil, err
		}
	}

	buildVersion := target.Version
	if buildVersion == "" {
		latest, err := c.LatestVersion(ctx)
		if err != nil {
			return nil, err
		}
		buildVersion = latest
	} else if err := ValidateBuildVersion(buildVersion); err != nil {
		return nil, fmt.Errorf("validate japan build version: %w", err)
	}

	var resourceRoot, patchVersion string
	if target.PatchVersion != "" {
		patchVersion = target.PatchVersion
		resourceRoot = strings.TrimSuffix(fmt.Sprintf(c.endpoints.AddressablesCatalogURLRoot, patchVersion), "/")
	} else {
		catalogURL, err := c.resolveCatalogURL(ctx, buildVersion)
		if err != nil {
			return nil, err
		}
		resourceRoot = strings.TrimSuffix(catalogURL, "/")
		patchVersion = extractJapanPatchVersion(resourceRoot)
	}

	return &JapanRelease{
		httpClient:   c.httpClient,
		endpoints:    c.endpoints,
		version:      buildVersion,
		patchVersion: patchVersion,
		resourceRoot: resourceRoot,
	}, nil
}

func (c *JapanClient) resolveCatalogURL(ctx context.Context, buildVersion string) (string, error) {
	configURL := fmt.Sprintf(c.endpoints.GetAssetsVersionURL, buildVersion)
	body, err := GetBytes(ctx, c.httpClient, configURL, configURL)
	if err != nil {
		return "", fmt.Errorf("get japan assets version: %w", err)
	}

	var serverInfo JapanServerInfoData
	if unmarshalErr := json.Unmarshal(body, &serverInfo); unmarshalErr != nil {
		return "", fmt.Errorf("unmarshal japan server info: %w", unmarshalErr)
	}
	logging.FromContext(ctx).DebugContext(ctx, "japan GameMainConfig", "serverInfoURL", serverInfo.ServerInfoDataURL)

	vcBody, err := GetBytes(ctx, c.httpClient, serverInfo.ServerInfoDataURL, serverInfo.ServerInfoDataURL)
	if err != nil {
		return "", fmt.Errorf("japan version-check: %w", err)
	}

	var vcResp JapanVersionCheckResponse
	if unmarshalErr := json.Unmarshal(vcBody, &vcResp); unmarshalErr != nil {
		return "", fmt.Errorf("unmarshal japan version-check response: %w", unmarshalErr)
	}

	for _, group := range vcResp.ConnectionGroups {
		if group.Name == serverInfo.DefaultConnectionGroup {
			if len(group.OverrideConnectionGroups) == 0 {
				return "", errors.New("no override connection groups found")
			}
			last := len(group.OverrideConnectionGroups) - 1
			return group.OverrideConnectionGroups[last].AddressablesCatalogURLRoot, nil
		}
	}

	return "", errors.New("get catalog root URL: default connection group not found")
}

// JapanRelease is an immutable, concurrency-safe snapshot of a resolved Japan release.
// It intentionally does not implement resourceapi.DeltaSource.
type JapanRelease struct {
	httpClient   *http.Client
	endpoints    JapanEndpoints
	version      string
	patchVersion string
	resourceRoot string
}

// Server returns resourceapi.ServerJapan.
func (*JapanRelease) Server() resourceapi.Server {
	return resourceapi.ServerJapan
}

// Version returns the resolved client build version.
func (r *JapanRelease) Version() string {
	return r.version
}

// PatchVersion returns the resolved patch identifier.
func (r *JapanRelease) PatchVersion() string {
	return r.patchVersion
}

// ListResources returns resources across all Japan catalogs matching the doublestar glob filter.
func (r *JapanRelease) ListResources(ctx context.Context, filter string) ([]resourceapi.Resource, error) {
	if err := ValidateGlob(filter); err != nil {
		return nil, fmt.Errorf("validate japan filter: %w", err)
	}

	tableResources, err := r.getTableResources(ctx)
	if err != nil {
		return nil, err
	}
	mediaResources, err := r.getMediaResources(ctx)
	if err != nil {
		return nil, err
	}
	bundleResources, err := r.getBundleResources(ctx)
	if err != nil {
		return nil, err
	}

	all := make([]resourceapi.Resource, 0, len(tableResources)+len(mediaResources)+len(bundleResources))
	all = append(all, tableResources...)
	all = append(all, mediaResources...)
	all = append(all, bundleResources...)

	filtered, err := FilterResources(all, filter)
	if err != nil {
		return nil, fmt.Errorf("filter japan resources: %w", err)
	}
	return filtered, nil
}

// DownloadResource opens a stream for resourcePath under this release's CDN root.
func (r *JapanRelease) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	fullURL := JoinResourceURL(r.resourceRoot, resourcePath)
	logging.FromContext(ctx).DebugContext(ctx, "japan DownloadResource", "url", fullURL)
	rc, size, err := GetStream(ctx, r.httpClient, fullURL, resourcePath)
	if err != nil {
		return nil, 0, fmt.Errorf("download japan resource %s: %w", resourcePath, err)
	}
	return rc, size, nil
}

// DownloadApplication opens a stream for the client application package at this release's build version.
func (r *JapanRelease) DownloadApplication(ctx context.Context) (io.ReadCloser, int64, error) {
	fullURL := fmt.Sprintf(r.endpoints.APKTemplateURL, r.version)
	logging.FromContext(ctx).DebugContext(ctx, "japan DownloadApplication", "url", fullURL)
	rc, size, err := GetStream(ctx, r.httpClient, fullURL, fullURL)
	if err != nil {
		return nil, 0, fmt.Errorf("download japan application: %w", err)
	}
	return rc, size, nil
}

// GetCatalog fetches and serializes the requested catalog bundle for this release.
func (r *JapanRelease) GetCatalog(
	ctx context.Context,
	catalogType resourceapi.CatalogType,
) (resourceapi.Catalog, error) {
	switch catalogType {
	case resourceapi.CatalogTypeTableBundle:
		tc, _, err := r.fetchTableCatalog(ctx)
		if err != nil {
			return resourceapi.Catalog{}, err
		}
		cat, err := MarshalJSONCatalog(catalogType, tc)
		if err != nil {
			return resourceapi.Catalog{}, fmt.Errorf("encode japan table catalog: %w", err)
		}
		return cat, nil
	case resourceapi.CatalogTypeMediaResources:
		mc, err := r.fetchMediaCatalog(ctx)
		if err != nil {
			return resourceapi.Catalog{}, err
		}
		cat, err := MarshalJSONCatalog(catalogType, mc)
		if err != nil {
			return resourceapi.Catalog{}, fmt.Errorf("encode japan media catalog: %w", err)
		}
		return cat, nil
	case resourceapi.CatalogTypeBundleDownloadInfo:
		info, err := r.fetchBundleDownloadInfo(ctx)
		if err != nil {
			return resourceapi.Catalog{}, err
		}
		cat, err := MarshalJSONCatalog(catalogType, info)
		if err != nil {
			return resourceapi.Catalog{}, fmt.Errorf("encode japan bundle download info: %w", err)
		}
		return cat, nil
	default:
		return resourceapi.Catalog{}, fmt.Errorf("unknown catalog type: %s", catalogType)
	}
}

func (r *JapanRelease) downloadBytes(ctx context.Context, resourcePath string) ([]byte, error) {
	fullURL := JoinResourceURL(r.resourceRoot, resourcePath)
	body, err := GetBytes(ctx, r.httpClient, fullURL, resourcePath)
	if err != nil {
		return nil, fmt.Errorf("download japan resource %s: %w", resourcePath, err)
	}
	return body, nil
}

func (r *JapanRelease) fetchTableCatalog(ctx context.Context) (*JapanTableCatalog, []byte, error) {
	raw, err := r.downloadBytes(ctx, japanTableCatalogPath)
	if err != nil {
		return nil, nil, fmt.Errorf("get japan table catalog: %w", err)
	}
	parsed, err := ParseJapanTableCatalog(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("parse japan table catalog: %w", err)
	}
	return parsed, raw, nil
}

func (r *JapanRelease) fetchMediaCatalog(ctx context.Context) (*JapanMediaCatalog, error) {
	raw, err := r.downloadBytes(ctx, japanMediaCatalogPath)
	if err != nil {
		return nil, fmt.Errorf("get japan media catalog: %w", err)
	}
	var mc JapanMediaCatalog
	if decodeErr := memorypack.Deserialize(raw, &mc); decodeErr != nil {
		return nil, fmt.Errorf("unmarshal japan media catalog: %w", decodeErr)
	}
	return &mc, nil
}

func (r *JapanRelease) fetchBundleDownloadInfo(ctx context.Context) (*JapanBundleDownloadInfo, error) {
	raw, err := r.downloadBytes(ctx, japanBundleDownloadInfoPath)
	if err != nil {
		return nil, fmt.Errorf("get japan bundle download info: %w", err)
	}
	var info JapanBundleDownloadInfo
	if decodeErr := json.Unmarshal(raw, &info); decodeErr != nil {
		return nil, fmt.Errorf("unmarshal japan bundle download info: %w", decodeErr)
	}
	return &info, nil
}

func (r *JapanRelease) getTableResources(ctx context.Context) ([]resourceapi.Resource, error) {
	tc, raw, err := r.fetchTableCatalog(ctx)
	if err != nil {
		return nil, err
	}

	resources := make([]resourceapi.Resource, 0, 1+len(tc.TableBundles)+len(tc.TablePatchPack))
	resources = append(resources, resourceapi.Resource{
		Path:          japanTableCatalogPath,
		Size:          int64(len(raw)),
		Hash:          fmt.Sprintf("%08x", crc32.ChecksumIEEE(raw)),
		HashAlgorithm: resourceapi.HashAlgorithmCRC32,
	})
	for _, key := range sortedMapKeys(tc.TableBundles) {
		bundle := tc.TableBundles[key]
		resources = append(resources, resourceapi.Resource{
			Path:          "TableBundles/" + NormalizeSlashPath(bundle.Path),
			Size:          bundle.Bytes,
			Hash:          fmt.Sprintf("%08x", bundle.Crc),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		})
	}
	for _, key := range sortedMapKeys(tc.TablePatchPack) {
		pack := tc.TablePatchPack[key]
		resources = append(resources, resourceapi.Resource{
			Path:          "TableBundles/" + NormalizeSlashPath(pack.Name),
			Size:          pack.Size,
			Hash:          fmt.Sprintf("%08x", pack.Crc),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		})
	}
	return resources, nil
}

func (r *JapanRelease) getMediaResources(ctx context.Context) ([]resourceapi.Resource, error) {
	mc, err := r.fetchMediaCatalog(ctx)
	if err != nil {
		return nil, err
	}

	resources := make([]resourceapi.Resource, 0, len(mc.MediaBundles))
	for _, key := range sortedMapKeys(mc.MediaBundles) {
		bundle := mc.MediaBundles[key]
		resources = append(resources, resourceapi.Resource{
			Path:          "MediaResources/" + NormalizeSlashPath(bundle.Path),
			Size:          bundle.Bytes,
			Hash:          fmt.Sprintf("%08x", bundle.Crc),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		})
	}
	return resources, nil
}

func (r *JapanRelease) getBundleResources(ctx context.Context) ([]resourceapi.Resource, error) {
	info, err := r.fetchBundleDownloadInfo(ctx)
	if err != nil {
		return nil, err
	}

	resources := make([]resourceapi.Resource, 0, len(info.FullPatchPacks))
	for _, pack := range info.FullPatchPacks {
		res := resourceapi.Resource{
			Path: "Android_PatchPack/" + NormalizeSlashPath(pack.PackName),
			Size: pack.PackSize,
		}
		if pack.hasCRC {
			res.Hash = fmt.Sprintf("%08x", pack.Crc)
			res.HashAlgorithm = resourceapi.HashAlgorithmCRC32
		}
		resources = append(resources, res)
	}
	return resources, nil
}

func validateJapanPatchVersion(patch string) error {
	if strings.Contains(patch, "..") || strings.ContainsAny(patch, `/\?#`) {
		return fmt.Errorf("%w: %q", resourceapi.ErrInvalidPatchVersion, patch)
	}
	for _, r := range patch {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("%w: %q", resourceapi.ErrInvalidPatchVersion, patch)
		}
	}
	return nil
}

func extractJapanPatchVersion(rootURL string) string {
	trimmed := strings.TrimSuffix(rootURL, "/")
	idx := strings.LastIndex(trimmed, "/")
	if idx < 0 {
		return trimmed
	}
	return trimmed[idx+1:]
}
