package global

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type MediaType int32

const (
	MediaTypeNone MediaType = iota
	MediaTypeAudio
	MediaTypeVideo
	MediaTypeTexture
)

type StorageType int32

const (
	StorageTypeNone StorageType = iota
	StorageTypeInBuild
	StorageTypePreload
	StorageTypeGameData
)

type MediaCatalog struct {
	MediaBundles map[string]MediaBundle `json:"MediaBundles"`
	Catalog      map[string]MediaBundle `json:"Catalog"`
}

type MediaBundle struct {
	Path        string      `json:"Path"`
	StorageType StorageType `json:"StorageType"`
	MediaType   MediaType   `json:"MediaType"`
}

type TableCatalog struct {
	TableBundles map[string]TableBundle `json:"TableBundles"`
	Catalog      map[string]TableBundle `json:"Catalog"`
}

type TableBundle struct {
	Path       string   `json:"Path"`
	Crc        int64    `json:"Crc"`
	IsPrologue bool     `json:"IsPrologue"`
	Includes   []string `json:"Includes"`
}

// ParseTableCatalog deserializes a Global TableCatalog.bytes payload.
func ParseTableCatalog(data []byte) (*TableCatalog, error) {
	if len(data) == 0 {
		return nil, errors.New("table catalog data is empty")
	}

	var tableCatalog TableCatalog
	if err := memorypack.Deserialize(data, &tableCatalog); err != nil {
		return nil, fmt.Errorf("failed to unmarshal table catalog: %w", err)
	}

	return &tableCatalog, nil
}

// Archives converts the Global TableCatalog into region-neutral archive metadata.
func (tc *TableCatalog) Archives() ([]resourceapi.Archive, error) {
	if tc == nil {
		return nil, nil
	}

	seen := make(map[string]resourceapi.Archive, len(tc.TableBundles)+len(tc.Catalog))
	archives := make([]resourceapi.Archive, 0, len(tc.TableBundles)+len(tc.Catalog))

	var err error
	if archives, err = appendBundleMap(archives, seen, tc.TableBundles); err != nil {
		return nil, err
	}
	if archives, err = appendBundleMap(archives, seen, tc.Catalog); err != nil {
		return nil, err
	}

	slices.SortFunc(archives, func(a, b resourceapi.Archive) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return archives, nil
}

func appendBundleMap(
	archives []resourceapi.Archive,
	seen map[string]resourceapi.Archive,
	entries map[string]TableBundle,
) ([]resourceapi.Archive, error) {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	for _, key := range keys {
		bundle := entries[key]
		name := bundle.Path
		if name == "" {
			name = key
		}
		crc, err := toCRC32(bundle.Crc)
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

func toCRC32(v int64) (uint32, error) {
	if v < 0 || v > math.MaxUint32 {
		return 0, fmt.Errorf("invalid CRC32 value %d", v)
	}
	return uint32(v), nil
}
