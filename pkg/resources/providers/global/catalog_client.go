package global

import (
	"context"
	"crypto/md5" //nolint:gosec //False positive: Using MD5 is not our choice.
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/shared"
)

const (
	bundleCatalogJSONPath  = "Catalog/Android/catalog_Android.json"
	bundleCatalogBytesPath = "Catalog/Android/catalog_Android.bytes"
)

// CatalogRetriever is a client for the catalog.
type CatalogRetriever struct {
	client *Client
}

// NewCatalogRetriever creates a new CatalogRetriever.
func NewCatalogRetriever(client *Client) *CatalogRetriever {
	return &CatalogRetriever{
		client: client,
	}
}

func (cr *CatalogRetriever) getResource(ctx context.Context, path string) ([]byte, error) {
	return cr.client.DownloadResourceToFile(ctx, path)
}

// GetTableCatalog retrieves and parses the table catalog.
func (cr *CatalogRetriever) GetTableCatalog(ctx context.Context) (*TableCatalog, error) {
	tableCatalogData, err := cr.getResource(ctx, "Catalog/TableBundles/TableCatalog.bytes")
	if err != nil {
		return nil, fmt.Errorf("failed to get table catalog: %w", err)
	}

	return ParseTableCatalog(tableCatalogData)
}

func (cr *CatalogRetriever) GetMediaCatalog(ctx context.Context) (*MediaCatalog, error) {
	mediaCatalogData, err := cr.getResource(ctx, "Catalog/MediaResources/MediaCatalog.bytes")
	if err != nil {
		return nil, fmt.Errorf("failed to get media catalog: %w", err)
	}

	var mediaCatalog MediaCatalog
	if decodeErr := memorypack.Deserialize(mediaCatalogData, &mediaCatalog); decodeErr != nil {
		return nil, fmt.Errorf("failed to unmarshal media catalog: %w", decodeErr)
	}

	return &mediaCatalog, nil
}

func (cr *CatalogRetriever) GetBundleDownloadInfo(ctx context.Context) (any, error) {
	manifest, err := cr.client.getResourceData(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get resource manifest: %w", err)
	}

	entry, found := findBundleCatalogEntry(manifest.Resources)
	if !found {
		return nil, fmt.Errorf(
			"bundle download info catalog not declared in manifest: %w",
			shared.ErrResourceNotFound,
		)
	}

	bundleDownloadInfoData, err := cr.getResource(ctx, entry.resource.ResourcePath)
	if err != nil {
		return nil, fmt.Errorf("failed to get bundle download info: %w", err)
	}

	if entry.isBinary {
		if verifyErr := verifyManifestResource(entry.resource, bundleDownloadInfoData); verifyErr != nil {
			return nil, fmt.Errorf("failed to verify bundle download info: %w", verifyErr)
		}
		return resourceapi.RawCatalog{
			Ext:  ".bytes",
			Data: bundleDownloadInfoData,
		}, nil
	}

	var bundleDownloadInfo any
	if decodeErr := json.Unmarshal(bundleDownloadInfoData, &bundleDownloadInfo); decodeErr != nil {
		return nil, fmt.Errorf("failed to unmarshal bundle download info: %w", decodeErr)
	}

	return &bundleDownloadInfo, nil
}

type bundleCatalogEntry struct {
	resource Resource
	isBinary bool
}

func findBundleCatalogEntry(resources []Resource) (bundleCatalogEntry, bool) {
	var jsonEntry *Resource
	for i := range resources {
		switch resources[i].ResourcePath {
		case bundleCatalogBytesPath:
			return bundleCatalogEntry{resource: resources[i], isBinary: true}, true
		case bundleCatalogJSONPath:
			jsonEntry = &resources[i]
		default:
		}
	}
	if jsonEntry != nil {
		return bundleCatalogEntry{resource: *jsonEntry, isBinary: false}, true
	}
	return bundleCatalogEntry{}, false
}

func verifyManifestResource(entry Resource, data []byte) error {
	if int64(len(data)) != entry.ResourceSize {
		return fmt.Errorf(
			"size mismatch for %s: got %d bytes, expected %d",
			entry.ResourcePath,
			len(data),
			entry.ResourceSize,
		)
	}
	sum := md5.Sum(data) //nolint:gosec //False positive: Using MD5 is not our choice.
	actualHash := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualHash, entry.ResourceHash) {
		return fmt.Errorf(
			"md5 mismatch for %s: got %s, expected %s",
			entry.ResourcePath,
			actualHash,
			entry.ResourceHash,
		)
	}
	return nil
}
