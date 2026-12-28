package resourceapi

type CatalogType string

const (
	CatalogTypeTableBundle        CatalogType = "TableBundles"
	CatalogTypeMediaResources     CatalogType = "MediaResources"
	CatalogTypeBundleDownloadInfo CatalogType = "BundleDownloadInfo"
)

// RawCatalog holds an unparsed binary catalog payload (such as Global
// BundleDownloadInfo.bytes) that callers should write verbatim using Ext.
type RawCatalog struct {
	Ext  string
	Data []byte
}
