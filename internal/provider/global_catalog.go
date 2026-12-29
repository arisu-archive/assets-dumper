package provider

import (
	"cmp"
	"crypto/md5" //nolint:gosec // MD5 is mandated by the Global asset manifest format.
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	globalTableCatalogPath       = "Catalog/TableBundles/TableCatalog.bytes"
	globalMediaCatalogPath       = "Catalog/MediaResources/MediaCatalog.bytes"
	globalBundleCatalogJSONPath  = "Catalog/Android/catalog_Android.json"
	globalBundleCatalogBytesPath = "Catalog/Android/catalog_Android.bytes"
)

// GlobalMediaType identifies the media category of a GlobalMediaBundle.
type GlobalMediaType int32

const (
	// GlobalMediaTypeNone indicates an unspecified media type.
	GlobalMediaTypeNone GlobalMediaType = iota
	// GlobalMediaTypeAudio indicates an audio asset.
	GlobalMediaTypeAudio
	// GlobalMediaTypeVideo indicates a video asset.
	GlobalMediaTypeVideo
	// GlobalMediaTypeTexture indicates a texture asset.
	GlobalMediaTypeTexture
)

// GlobalStorageType identifies where a GlobalMediaBundle is stored.
type GlobalStorageType int32

const (
	// GlobalStorageTypeNone indicates an unspecified storage class.
	GlobalStorageTypeNone GlobalStorageType = iota
	// GlobalStorageTypeInBuild indicates an asset packaged inside the app build.
	GlobalStorageTypeInBuild
	// GlobalStorageTypePreload indicates a preloaded asset.
	GlobalStorageTypePreload
	// GlobalStorageTypeGameData indicates a downloadable game data asset.
	GlobalStorageTypeGameData
)

// GlobalMediaCatalog models the MemoryPack-encoded Global MediaCatalog.bytes payload.
type GlobalMediaCatalog struct {
	MediaBundles map[string]GlobalMediaBundle `json:"MediaBundles"`
	Catalog      map[string]GlobalMediaBundle `json:"Catalog"`
}

// GlobalMediaBundle models a single media entry inside GlobalMediaCatalog.
type GlobalMediaBundle struct {
	Path        string            `json:"Path"`
	StorageType GlobalStorageType `json:"StorageType"`
	MediaType   GlobalMediaType   `json:"MediaType"`
}

// GlobalTableCatalog models the MemoryPack-encoded Global TableCatalog.bytes payload.
type GlobalTableCatalog struct {
	TableBundles map[string]GlobalTableBundle `json:"TableBundles"`
	Catalog      map[string]GlobalTableBundle `json:"Catalog"`
}

// GlobalTableBundle models a 4-field Global table bundle entry in C# MemoryPack positional order.
type GlobalTableBundle struct {
	Path       string   `json:"Path"`
	Crc        int64    `json:"Crc"`
	IsPrologue bool     `json:"IsPrologue"`
	Includes   []string `json:"Includes"`
}

// ParseGlobalTableCatalog deserializes a Global TableCatalog.bytes payload.
func ParseGlobalTableCatalog(data []byte) (*GlobalTableCatalog, error) {
	if len(data) == 0 {
		return nil, errors.New("table catalog data is empty")
	}

	var tableCatalog GlobalTableCatalog
	if err := memorypack.Deserialize(data, &tableCatalog); err != nil {
		return nil, fmt.Errorf("unmarshal table catalog: %w", err)
	}

	return &tableCatalog, nil
}

// Archives converts the GlobalTableCatalog into region-neutral archive metadata.
func (tc *GlobalTableCatalog) Archives() ([]resourceapi.Archive, error) {
	if tc == nil {
		return nil, nil
	}

	seen := make(map[string]resourceapi.Archive, len(tc.TableBundles)+len(tc.Catalog))
	archives := make([]resourceapi.Archive, 0, len(tc.TableBundles)+len(tc.Catalog))

	var err error
	if archives, err = appendGlobalBundleMap(archives, seen, tc.TableBundles); err != nil {
		return nil, err
	}
	if archives, err = appendGlobalBundleMap(archives, seen, tc.Catalog); err != nil {
		return nil, err
	}

	slices.SortFunc(archives, func(a, b resourceapi.Archive) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return archives, nil
}

func appendGlobalBundleMap(
	archives []resourceapi.Archive,
	seen map[string]resourceapi.Archive,
	entries map[string]GlobalTableBundle,
) ([]resourceapi.Archive, error) {
	for _, key := range sortedMapKeys(entries) {
		bundle := entries[key]
		name := bundle.Path
		if name == "" {
			name = key
		}
		crc, err := ToCRC32(bundle.Crc)
		if err != nil {
			return nil, fmt.Errorf("invalid table bundle %q: %w", name, err)
		}
		candidate := resourceapi.Archive{
			Name:     name,
			CRC32:    crc,
			Includes: slices.Clone(bundle.Includes),
		}
		if existing, exists := seen[name]; exists {
			if existing.CRC32 != candidate.CRC32 || !slices.Equal(existing.Includes, candidate.Includes) {
				return nil, fmt.Errorf("conflicting duplicate table bundle %q", name)
			}
			continue
		}
		seen[name] = candidate
		archives = append(archives, candidate)
	}
	return archives, nil
}

type globalBundleCatalogEntry struct {
	resource GlobalResource
	isBinary bool
}

func findGlobalBundleCatalogEntry(resources []GlobalResource) (globalBundleCatalogEntry, bool) {
	var jsonEntry *GlobalResource
	for i := range resources {
		switch resources[i].ResourcePath {
		case globalBundleCatalogBytesPath:
			return globalBundleCatalogEntry{resource: resources[i], isBinary: true}, true
		case globalBundleCatalogJSONPath:
			jsonEntry = &resources[i]
		default:
		}
	}
	if jsonEntry != nil {
		return globalBundleCatalogEntry{resource: *jsonEntry, isBinary: false}, true
	}
	return globalBundleCatalogEntry{}, false
}

func verifyGlobalManifestResource(entry GlobalResource, data []byte) error {
	if int64(len(data)) != entry.ResourceSize {
		return fmt.Errorf(
			"size mismatch for %s: got %d bytes, expected %d",
			entry.ResourcePath,
			len(data),
			entry.ResourceSize,
		)
	}
	sum := md5.Sum(data) //nolint:gosec // MD5 is mandated by the Global asset manifest format.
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
