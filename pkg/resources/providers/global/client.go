package global

import (
	"context"
	"crypto/md5" //nolint:gosec //False positive: Using MD5 is not our choice.
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/bmatcuk/doublestar/v4"
	"github.com/go-resty/resty/v2"
	"github.com/google/uuid"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/shared"
)

var _ resourceapi.Client = (*Client)(nil)

type Client struct {
	client           *resty.Client
	retriever        *CatalogRetriever
	resourcePath     string
	resourceURI      string
	version          string
	patchVersion     int64
	selectedPatchKey string
	patchPath        string
	patchURI         string
}

func NewClient(client *resty.Client) *Client {
	c := &Client{
		client: client,
	}
	c.retriever = NewCatalogRetriever(c)
	return c
}

func NewClientWithRetriever(client *resty.Client, retriever *CatalogRetriever) *Client {
	c := &Client{
		client:    client,
		retriever: retriever,
	}
	return c
}

func (c *Client) WithVersion(version string) resourceapi.Client {
	c.version = version
	c.selectedPatchKey = ""
	return c
}

func (c *Client) WithPatchVersion(patchVersion string) resourceapi.Client {
	patch, err := strconv.ParseInt(patchVersion, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("invalid patch version: %s", patchVersion))
	}
	c.patchVersion = patch
	c.selectedPatchKey = ""
	return c
}

func (c *Client) GetCatalog(ctx context.Context, catalogType resourceapi.CatalogType) (any, error) {
	switch catalogType {
	case resourceapi.CatalogTypeTableBundle:
		return c.retriever.GetTableCatalog(ctx)
	case resourceapi.CatalogTypeMediaResources:
		return c.retriever.GetMediaCatalog(ctx)
	case resourceapi.CatalogTypeBundleDownloadInfo:
		return c.retriever.GetBundleDownloadInfo(ctx)
	default:
		return nil, fmt.Errorf("unknown catalog type: %s", catalogType)
	}
}

func (c *Client) getResourceData(ctx context.Context) (*ResourceData, error) {
	if _, err := c.getResourceURI(ctx); err != nil {
		return nil, fmt.Errorf("failed to get resource path: %w", err)
	}

	resp, err := c.client.R().SetContext(ctx).Get(c.resourcePath)
	if err != nil {
		return nil, fmt.Errorf("failed to download resource: %w", err)
	}
	if statusErr := checkResponseStatus(resp, c.resourcePath); statusErr != nil {
		return nil, statusErr
	}
	slog.DebugContext(ctx, "listResources", "bytes", len(resp.Body()))

	var result ResourceData
	if err = json.Unmarshal(resp.Body(), &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return &result, nil
}

func (c *Client) ListResources(ctx context.Context, filter string) ([]resourceapi.Resource, error) {
	if !doublestar.ValidatePattern(filter) {
		return nil, fmt.Errorf("invalid filter pattern %q: %w", filter, doublestar.ErrBadPattern)
	}

	result, err := c.getResourceData(ctx)
	if err != nil {
		return nil, err
	}

	resources := make([]resourceapi.Resource, 0, len(result.Resources))
	for _, resource := range result.Resources {
		slog.DebugContext(ctx, "resource", "resource", resource.ResourcePath)
		// Given a list of folder paths, we need to filter out the ones that don't match the filter using glob.
		matches, matchErr := doublestar.Match(filter, resource.ResourcePath)
		if matchErr != nil {
			return nil, fmt.Errorf("failed to match resource: %w", matchErr)
		}
		if matches {
			resources = append(resources, resourceapi.Resource{
				Path: resource.ResourcePath,
				Size: resource.ResourceSize,
				Hash: resource.ResourceHash,
			})
		}
	}

	return resources, nil
}

func (c *Client) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	resourceURI, err := c.getResourceURI(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get resource path: %w", err)
	}
	fullPath := fmt.Sprintf("%s/%s", resourceURI, strings.TrimPrefix(resourcePath, "/"))
	slog.DebugContext(ctx, "DownloadResource", "fullPath", fullPath)
	resp, err := c.client.R().SetDoNotParseResponse(true).SetContext(ctx).Get(fullPath)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to download resource: %w", err)
	}
	if statusErr := checkDownloadStatus(resp, resourcePath); statusErr != nil {
		return nil, 0, statusErr
	}
	return resp.RawBody(), resp.RawResponse.ContentLength, nil
}

func (c *Client) DownloadPatch(ctx context.Context, patchPath string) (io.ReadCloser, int64, error) {
	patchURI, err := c.getPatchURI(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get resource path: %w", err)
	}
	fullPath := fmt.Sprintf("%s/%s", patchURI, strings.TrimPrefix(patchPath, "/"))
	slog.DebugContext(ctx, "DownloadPatch", "fullPath", fullPath)
	resp, err := c.client.R().SetDoNotParseResponse(true).SetContext(ctx).Get(fullPath)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to download patch: %w", err)
	}
	if statusErr := checkDownloadStatus(resp, patchPath); statusErr != nil {
		return nil, 0, statusErr
	}
	return resp.RawBody(), resp.RawResponse.ContentLength, nil
}

func (c *Client) DownloadApplication(ctx context.Context) (io.ReadCloser, int64, error) {
	version := c.version
	if version == "" {
		var err error
		version, err = c.GetLatestVersion(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to get version: %w", err)
		}
	}
	fullPath := fmt.Sprintf(APKTemplateURL, version)
	slog.DebugContext(ctx, "DownloadApplication", "fullPath", fullPath)
	resp, err := c.client.R().SetDoNotParseResponse(true).SetContext(ctx).Get(fullPath)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to download application: %w", err)
	}
	if statusErr := checkDownloadStatus(resp, fullPath); statusErr != nil {
		return nil, 0, statusErr
	}
	return resp.RawBody(), resp.RawResponse.ContentLength, nil
}

func (c *Client) DownloadResourceToFile(ctx context.Context, resourcePath string) ([]byte, error) {
	resourceURI, err := c.getResourceURI(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get resource path: %w", err)
	}
	fullPath := fmt.Sprintf("%s/%s", resourceURI, strings.TrimPrefix(resourcePath, "/"))
	slog.DebugContext(ctx, "DownloadResourceToFile", "fullPath", fullPath)
	resp, err := c.client.R().SetContext(ctx).Get(fullPath)
	if err != nil {
		return nil, fmt.Errorf("failed to download resource: %w", err)
	}
	if statusErr := checkResponseStatus(resp, resourcePath); statusErr != nil {
		return nil, statusErr
	}
	body := resp.Body()
	slog.DebugContext(ctx, "DownloadResourceToFile", "bytes", len(body), "preview", body[:min(len(body), 100)])
	return body, nil
}

func (c *Client) GetLatestVersion(ctx context.Context) (string, error) {
	resp, err := c.client.R().SetContext(ctx).Get(GetVersionURL)
	if err != nil {
		return "", fmt.Errorf("failed to get version: %w", err)
	}
	if resp.StatusCode() != http.StatusOK {
		return "", fmt.Errorf("failed to get version: unexpected status %d", resp.StatusCode())
	}
	slog.DebugContext(ctx, "getVersion", "resp", resp.Body())
	version := strings.TrimSpace(string(resp.Body()))
	if !regexp.MustCompile(`^[0-9]+(\.[0-9]+)+$`).MatchString(version) {
		return "", fmt.Errorf("invalid version body: %w", shared.ErrInvalidBuildVersion)
	}
	return version, nil
}

func (c *Client) GetLatestPatchVersion(ctx context.Context) (string, error) {
	versionCheckResp, err := c.versionCheck(ctx)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(versionCheckResp.Patch.PatchVersion, 10), nil
}

func (c *Client) ListPatches(ctx context.Context, filter string) ([]resourceapi.Resource, error) {
	if !doublestar.ValidatePattern(filter) {
		return nil, fmt.Errorf("invalid filter pattern %q: %w", filter, doublestar.ErrBadPattern)
	}

	if _, err := c.getPatchURI(ctx); err != nil {
		return nil, fmt.Errorf("failed to get patch path: %w", err)
	}
	resp, err := c.client.R().SetContext(ctx).Get(c.patchPath)
	if err != nil {
		return nil, fmt.Errorf("failed to download patch: %w", err)
	}
	if statusErr := checkResponseStatus(resp, c.patchPath); statusErr != nil {
		return nil, statusErr
	}
	slog.DebugContext(ctx, "listPatches", "bytes", len(resp.Body()))
	var result ResourceData
	err = json.Unmarshal(resp.Body(), &result)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	patches := make([]resourceapi.Resource, 0, len(result.Resources))
	for _, patch := range result.Resources {
		slog.DebugContext(ctx, "listPatches", "resource", patch.ResourcePath)
		// Given a list of folder paths, we need to filter out the ones that don't match the filter using glob.
		matches, matchErr := doublestar.Match(filter, patch.ResourcePath)
		if matchErr != nil {
			return nil, fmt.Errorf("failed to match patch: %w", matchErr)
		}
		if matches {
			patches = append(patches, resourceapi.Resource{
				Path: patch.ResourcePath,
				Size: patch.ResourceSize,
				Hash: patch.ResourceHash,
			})
		}
	}

	return patches, nil
}

func (c *Client) IsResourceCached(_ context.Context, resource resourceapi.Resource, fullPath string) bool {
	// 1. If file not found, download it.
	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		return false
	}
	// 2. If file found, compare the file hash.
	ourHash, err := c.ComputeHash(fullPath)
	if err != nil {
		return false
	}
	if ourHash != resource.Hash {
		return false
	}
	return true
}

func (*Client) ComputeHash(fullPath string) (string, error) {
	// Read the file, using MD5.
	reader, err := os.Open(fullPath)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %w", err)
	}
	defer reader.Close()
	hash := md5.New() //nolint:gosec //False positive: Using MD5 is not our choice.
	if _, copyErr := io.Copy(hash, reader); copyErr != nil {
		return "", fmt.Errorf("failed to copy file: %w", copyErr)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (c *Client) versionCheck(ctx context.Context) (*VersionCheckResponse, error) {
	buildVersion := c.version
	if buildVersion == "" {
		var err error
		buildVersion, err = c.GetLatestVersion(ctx)
		if err != nil {
			return nil, err
		}
	}
	buildNumber, err := semver.NewVersion(buildVersion)
	if err != nil {
		return nil, shared.ErrInvalidBuildVersion
	}

	// country := Locale.getDefault().getCountry()
	// language := Locale.getDefault().getLanguage()
	// sdk_version is hardcoded in app source code.
	resp, err := c.client.R().
		SetContext(ctx).
		SetBody(map[string]any{
			"advertising_id":     uuid.New().String(),
			"country":            DefaultCountry,
			"curr_build_number":  buildNumber.Patch(),
			"curr_build_version": buildVersion,
			"sdk_version":        SdkVersion,
			"curr_patch_version": DefaultPatchVersion,
			"language":           DefaultLanguage,
			"market_code":        MarketCodePlayStore,
			"market_game_id":     AppBundleID,
		}).
		SetHeaders(map[string]string{
			"Content-Type": "application/json; charset=utf-8",
			"User-Agent":   "Dalvik/2.1.0 (Linux; U; Android 14; Pixel 7 Build/TP1A.221005.003)",
		}).
		Post(VersionCheckURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	slog.DebugContext(ctx, "versionCheck", "resp", string(resp.Body()))

	if resp.StatusCode() != http.StatusOK {
		return nil, fmt.Errorf("failed to perform version check: unexpected status %d", resp.StatusCode())
	}

	var result VersionCheckResponse
	err = json.Unmarshal(resp.Body(), &result)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return &result, nil
}

func (c *Client) getResourceURI(ctx context.Context) (string, error) {
	if c.resourceURI != "" {
		return c.resourceURI, nil
	}

	versionCheckResp, err := c.versionCheck(ctx)
	if err != nil {
		return "", err
	}
	if c.patchVersion != 0 && versionCheckResp.Patch.PatchVersion != c.patchVersion {
		return "", fmt.Errorf(
			"%w: requested %d, got %d",
			shared.ErrPatchVersionNotFound,
			c.patchVersion,
			versionCheckResp.Patch.PatchVersion,
		)
	}
	parsedURL, err := url.Parse(versionCheckResp.Patch.ResourcePath)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	slog.DebugContext(ctx, "getResourceURI", "parsedURL", parsedURL)
	// Remove the filename from the path
	dir, _ := path.Split(parsedURL.Path)
	parsedURL.Path = dir
	c.resourcePath = versionCheckResp.Patch.ResourcePath
	c.resourceURI = strings.TrimSuffix(parsedURL.String(), "/")
	return c.resourceURI, nil
}

func (c *Client) getPatchURI(ctx context.Context) (string, error) {
	versionCheckResp, err := c.versionCheck(ctx)
	if err != nil {
		return "", err
	}
	parsedURL, err := url.Parse(versionCheckResp.Patch.ResourcePath)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	slog.DebugContext(ctx, "getPatchURI", "parsedURL", parsedURL)
	// Remove the filename from the path
	dir, _ := path.Split(parsedURL.Path)
	parsedURL.Path = dir
	if c.patchVersion != 0 {
		return c.selectPatchByKey(versionCheckResp.Patch.BdiffPath, strconv.FormatInt(c.patchVersion, 10))
	}
	if c.selectedPatchKey != "" {
		return c.selectPatchByKey(versionCheckResp.Patch.BdiffPath, c.selectedPatchKey)
	}
	return c.selectFirstPatch(versionCheckResp.Patch.BdiffPath)
}

func (c *Client) selectPatchByKey(bdiffPaths []map[string]string, key string) (string, error) {
	for _, bdiffPatchMap := range bdiffPaths {
		if patchURL, ok := bdiffPatchMap[key]; ok {
			return c.setPatchURL(patchURL)
		}
	}
	return "", shared.ErrPatchVersionNotFound
}

func (c *Client) selectFirstPatch(bdiffPaths []map[string]string) (string, error) {
	for _, bdiffPatchMap := range bdiffPaths {
		if len(bdiffPatchMap) == 0 {
			continue
		}
		keys := make([]string, 0, len(bdiffPatchMap))
		for k := range bdiffPatchMap {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		key := keys[0]
		patchURI, err := c.setPatchURL(bdiffPatchMap[key])
		if err != nil {
			return "", err
		}
		c.selectedPatchKey = key
		return patchURI, nil
	}
	return "", shared.ErrPatchVersionNotFound
}

func (c *Client) setPatchURL(patchURL string) (string, error) {
	parsedPatchURL, parseErr := url.Parse(patchURL)
	if parseErr != nil {
		return "", fmt.Errorf("failed to parse URL: %w", parseErr)
	}
	c.patchPath = patchURL
	d, _ := path.Split(parsedPatchURL.Path)
	parsedPatchURL.Path = d
	c.patchURI = strings.TrimSuffix(parsedPatchURL.String(), "/")
	return c.patchURI, nil
}

func checkDownloadStatus(resp *resty.Response, target string) error {
	status := resp.StatusCode()
	if status == http.StatusOK {
		return nil
	}
	if resp.RawBody() != nil {
		_ = resp.RawBody().Close()
	}
	if status == http.StatusNotFound || status == http.StatusForbidden {
		return fmt.Errorf("failed to download %s (status %d): %w", target, status, shared.ErrResourceNotFound)
	}
	return fmt.Errorf("failed to download %s: unexpected HTTP status %d", target, status)
}

func checkResponseStatus(resp *resty.Response, target string) error {
	status := resp.StatusCode()
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusNotFound || status == http.StatusForbidden {
		return fmt.Errorf("failed to download %s (status %d): %w", target, status, shared.ErrResourceNotFound)
	}
	return fmt.Errorf("failed to download %s: unexpected HTTP status %d", target, status)
}
