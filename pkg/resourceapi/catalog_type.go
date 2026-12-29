package resourceapi

import "bytes"

// CatalogType identifies a game catalog bundle published by a release.
type CatalogType string

const (
	// CatalogTypeTableBundle identifies the table bundles catalog.
	CatalogTypeTableBundle CatalogType = "TableBundles"
	// CatalogTypeMediaResources identifies the media resources catalog.
	CatalogTypeMediaResources CatalogType = "MediaResources"
	// CatalogTypeBundleDownloadInfo identifies the asset bundle download info catalog.
	CatalogTypeBundleDownloadInfo CatalogType = "BundleDownloadInfo"
)

// IsValid reports whether t is a supported CatalogType.
func (t CatalogType) IsValid() bool {
	switch t {
	case CatalogTypeTableBundle, CatalogTypeMediaResources, CatalogTypeBundleDownloadInfo:
		return true
	default:
		return false
	}
}

// Catalog holds a serialized catalog payload retrieved from a Release.
// Ext includes the leading dot (for example ".json" or ".bytes").
type Catalog struct {
	Type CatalogType
	Ext  string
	Data []byte
}

// Clone returns a deep copy of c so callers cannot alias c.Data.
func (c Catalog) Clone() Catalog {
	return Catalog{
		Type: c.Type,
		Ext:  c.Ext,
		Data: bytes.Clone(c.Data),
	}
}
