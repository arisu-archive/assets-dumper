package japan

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"slices"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// CatalogRetriever is a client for the catalog.
type CatalogRetriever struct {
	client resourceapi.Client
}

// NewCatalogRetriever creates a new CatalogRetriever.
func NewCatalogRetriever(client resourceapi.Client) *CatalogRetriever {
	return &CatalogRetriever{
		client: client,
	}
}

func (cr *CatalogRetriever) getResource(ctx context.Context, path string) ([]byte, error) {
	r, _, dlErr := cr.client.DownloadResource(ctx, path)
	if dlErr != nil {
		return nil, fmt.Errorf("failed to get resource: %w", dlErr)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to read resource: %w", err)
	}
	return data, nil
}

// CollectAllResources collects all resources from the catalog.
func (cr *CatalogRetriever) CollectAllResources(ctx context.Context) ([]resourceapi.Resource, error) {
	// Get table catalog resources
	tableResources, err := cr.GetTableResources(ctx)
	if err != nil {
		return nil, err
	}

	// Get media catalog resources
	mediaResources, err := cr.GetMediaResources(ctx)
	if err != nil {
		return nil, err
	}

	// Get bundle download info resources
	bundleResources, err := cr.GetBundleResources(ctx)
	if err != nil {
		return nil, err
	}

	// Combine all resources
	totalSize := len(tableResources) + len(mediaResources) + len(bundleResources)
	resources := make([]resourceapi.Resource, 0, totalSize)
	resources = append(resources, tableResources...)
	resources = append(resources, mediaResources...)
	resources = append(resources, bundleResources...)

	return resources, nil
}

func (cr *CatalogRetriever) getTableCatalogRaw(ctx context.Context) (*TableCatalog, []byte, error) {
	tableCatalogData, err := cr.getResource(ctx, "TableBundles/TableCatalog.bytes")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get table catalog: %w", err)
	}

	tableCatalog, decodeErr := ParseTableCatalog(tableCatalogData)
	if decodeErr != nil {
		return nil, nil, decodeErr
	}

	return tableCatalog, tableCatalogData, nil
}

// GetTableCatalog retrieves and parses the table catalog.
func (cr *CatalogRetriever) GetTableCatalog(ctx context.Context) (*TableCatalog, error) {
	tableCatalog, _, err := cr.getTableCatalogRaw(ctx)
	if err != nil {
		return nil, err
	}

	return tableCatalog, nil
}

func (cr *CatalogRetriever) GetMediaCatalog(ctx context.Context) (*MediaCatalog, error) {
	mediaCatalogData, err := cr.getResource(ctx, "MediaResources/Catalog/MediaCatalog.bytes")
	if err != nil {
		return nil, fmt.Errorf("failed to get media catalog: %w", err)
	}

	var mediaCatalog MediaCatalog
	if decodeErr := memorypack.Deserialize(mediaCatalogData, &mediaCatalog); decodeErr != nil {
		return nil, fmt.Errorf("failed to unmarshal media catalog: %w", decodeErr)
	}

	return &mediaCatalog, nil
}

func (cr *CatalogRetriever) GetBundleDownloadInfo(ctx context.Context) (*BundleDownloadInfo, error) {
	bundleDownloadInfoData, err := cr.getResource(ctx, "Android_PatchPack/BundlePackingInfo.json")
	if err != nil {
		return nil, fmt.Errorf("failed to get bundle download info: %w", err)
	}

	var bundleDownloadInfo BundleDownloadInfo
	if decodeErr := json.Unmarshal(bundleDownloadInfoData, &bundleDownloadInfo); decodeErr != nil {
		return nil, fmt.Errorf("failed to unmarshal bundle download info: %w", decodeErr)
	}

	return &bundleDownloadInfo, nil
}

// GetTableResources retrieves and parses table resources from the catalog.
func (cr *CatalogRetriever) GetTableResources(ctx context.Context) ([]resourceapi.Resource, error) {
	tableCatalog, rawData, err := cr.getTableCatalogRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get table catalog: %w", err)
	}

	resources := make(
		[]resourceapi.Resource,
		0,
		1+len(tableCatalog.TableBundles)+len(tableCatalog.TablePatchPack),
	)
	resources = append(resources, resourceapi.Resource{
		Path: "TableBundles/TableCatalog.bytes",
		Size: int64(len(rawData)),
		Hash: fmt.Sprintf("%08x", crc32.ChecksumIEEE(rawData)),
	})
	for _, tableBundle := range tableCatalog.TableBundles {
		resources = append(resources, resourceapi.Resource{
			Path: "TableBundles/" + tableBundle.Path,
			Size: tableBundle.Bytes,
			Hash: fmt.Sprintf("%08x", tableBundle.Crc),
		})
	}
	for _, pack := range tableCatalog.TablePatchPack {
		resources = append(resources, resourceapi.Resource{
			Path: "TableBundles/" + pack.Name,
			Size: pack.Size,
			Hash: fmt.Sprintf("%08x", pack.Crc),
		})
	}
	slices.SortFunc(resources, func(a, b resourceapi.Resource) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return resources, nil
}

// GetMediaResources retrieves and parses media resources from the catalog.
func (cr *CatalogRetriever) GetMediaResources(ctx context.Context) ([]resourceapi.Resource, error) {
	mediaCatalog, err := cr.GetMediaCatalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get media catalog: %w", err)
	}

	resources := make([]resourceapi.Resource, 0, len(mediaCatalog.MediaBundles))
	for _, mediaBundle := range mediaCatalog.MediaBundles {
		resources = append(resources, resourceapi.Resource{
			Path: "MediaResources/" + mediaBundle.Path,
			Size: mediaBundle.Bytes,
			Hash: fmt.Sprintf("%08x", mediaBundle.Crc),
		})
	}
	slices.SortFunc(resources, func(a, b resourceapi.Resource) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return resources, nil
}

// GetBundleResources retrieves and parses bundle resources from the catalog.
func (cr *CatalogRetriever) GetBundleResources(ctx context.Context) ([]resourceapi.Resource, error) {
	bundleDownloadInfo, err := cr.GetBundleDownloadInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get bundle download info: %w", err)
	}

	resources := make([]resourceapi.Resource, 0, len(bundleDownloadInfo.FullPatchPacks))
	for _, resource := range bundleDownloadInfo.FullPatchPacks {
		resources = append(resources, resourceapi.Resource{
			Path: "Android_PatchPack/" + resource.PackName,
			Size: resource.PackSize,
			Hash: fmt.Sprintf("%08x", resource.Crc),
		})
	}
	slices.SortFunc(resources, func(a, b resourceapi.Resource) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return resources, nil
}
