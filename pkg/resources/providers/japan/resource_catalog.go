package japan

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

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

type MediaCatalog struct {
	MediaBundles map[string]MediaBundle `json:"MediaBundles"`
}

type MediaBundle struct {
	Path            string    `json:"Path"`
	FileName        string    `json:"FileName"`
	Bytes           int64     `json:"Bytes"`
	Crc             int64     `json:"Crc"`
	IsPrologue      bool      `json:"IsPrologue"`
	IsSplitDownload bool      `json:"IsSplitDownload"`
	MediaType       MediaType `json:"MediaType"`
}

type TableCatalog struct {
	TableBundles   map[string]TableBundle    `json:"TableBundles"`
	TablePatchPack map[string]TablePatchPack `json:"TablePatchPack"`
}

type TablePatchPack struct {
	Name        string        `json:"Name"`
	Size        int64         `json:"Size"`
	Crc         int64         `json:"Crc"`
	IsPrologue  bool          `json:"IsPrologue"`
	BundleFiles []TableBundle `json:"BundleFiles"`
}

type TableBundle struct {
	Path            string   `json:"Path"`
	Bytes           int64    `json:"Bytes"`
	Crc             int64    `json:"Crc"`
	IsInBuild       bool     `json:"IsInBuild"`
	IsChanged       bool     `json:"IsChanged"`
	IsPrologue      bool     `json:"IsPrologue"`
	IsSplitDownload bool     `json:"IsSplitDownload"`
	Includes        []string `json:"Includes"`
}

type BundleDownloadInfo struct {
	Milestone      string      `json:"Milestone"`
	PatchVersion   int64       `json:"PatchVersion"`
	FullPatchPacks []PatchPack `json:"FullPatchPacks"`
}

type PatchPack struct {
	PackName        string       `json:"PackName"`
	PackSize        int64        `json:"PackSize"`
	Crc             int64        `json:"Crc"`
	IsPrologue      bool         `json:"IsPrologue"`
	IsSplitDownload bool         `json:"IsSplitDownload"`
	BundleFiles     []BundleFile `json:"BundleFiles"`
}

type BundleFile struct {
	Name            string `json:"Name"`
	Size            int64  `json:"Size"`
	Crc             int64  `json:"Crc"`
	IsPrologue      bool   `json:"IsPrologue"`
	IsSplitDownload bool   `json:"IsSplitDownload"`
}

// ParseTableCatalog deserializes a Japan TableCatalog.bytes payload.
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

// Archives converts the Japan TableCatalog into region-neutral archive metadata.
func (tc *TableCatalog) Archives() ([]resourceapi.Archive, error) {
	if tc == nil {
		return nil, nil
	}

	lookup := tc.buildIncludesLookup()
	archives := make([]resourceapi.Archive, 0, len(tc.TableBundles)+len(tc.TablePatchPack))

	for key, bundle := range tc.TableBundles {
		name := bundle.Path
		if name == "" {
			name = key
		}
		archive, err := tableBundleToArchive(name, bundle, bundle.Includes)
		if err != nil {
			return nil, fmt.Errorf("invalid table bundle %q: %w", name, err)
		}
		archives = append(archives, archive)
	}

	for key, pack := range tc.TablePatchPack {
		packName := pack.Name
		if packName == "" {
			packName = key
		}
		packArchive, err := tablePatchPackToArchive(packName, pack, lookup)
		if err != nil {
			return nil, fmt.Errorf("invalid table patch pack %q: %w", packName, err)
		}
		archives = append(archives, packArchive)
	}

	slices.SortFunc(archives, func(a, b resourceapi.Archive) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return archives, nil
}

type includesLookup struct {
	byExact map[string][]string
	byLower map[string][]string
}

func (tc *TableCatalog) buildIncludesLookup() includesLookup {
	lookup := includesLookup{
		byExact: make(map[string][]string, len(tc.TableBundles)),
		byLower: make(map[string][]string, len(tc.TableBundles)),
	}
	for key, bundle := range tc.TableBundles {
		if len(bundle.Includes) == 0 {
			continue
		}
		name := bundle.Path
		if name == "" {
			name = key
		}
		lookup.byExact[name] = bundle.Includes
		lookup.byLower[strings.ToLower(name)] = bundle.Includes
	}
	return lookup
}

func (l includesLookup) find(name string) []string {
	if found, ok := l.byExact[name]; ok {
		return found
	}
	return l.byLower[strings.ToLower(name)]
}

func tablePatchPackToArchive(
	packName string,
	pack TablePatchPack,
	lookup includesLookup,
) (resourceapi.Archive, error) {
	if pack.Size < 0 {
		return resourceapi.Archive{}, fmt.Errorf("negative size %d", pack.Size)
	}
	packCRC, err := toCRC32(pack.Crc)
	if err != nil {
		return resourceapi.Archive{}, err
	}

	inner := make([]resourceapi.Archive, 0, len(pack.BundleFiles))
	for _, bf := range pack.BundleFiles {
		if bf.Path == "" {
			return resourceapi.Archive{}, errors.New("empty inner bundle path")
		}
		includes := bf.Includes
		if len(includes) == 0 {
			includes = lookup.find(bf.Path)
		}
		innerArchive, innerErr := tableBundleToArchive(bf.Path, bf, includes)
		if innerErr != nil {
			return resourceapi.Archive{}, fmt.Errorf("invalid inner bundle %q: %w", bf.Path, innerErr)
		}
		inner = append(inner, innerArchive)
	}

	return resourceapi.Archive{
		Name:  packName,
		Size:  pack.Size,
		CRC32: packCRC,
		Inner: inner,
	}, nil
}

func tableBundleToArchive(name string, bundle TableBundle, includes []string) (resourceapi.Archive, error) {
	if bundle.Bytes < 0 {
		return resourceapi.Archive{}, fmt.Errorf("negative size %d", bundle.Bytes)
	}
	crc, err := toCRC32(bundle.Crc)
	if err != nil {
		return resourceapi.Archive{}, err
	}
	return resourceapi.Archive{
		Name:     name,
		Size:     bundle.Bytes,
		CRC32:    crc,
		Includes: slices.Clone(includes),
	}, nil
}

func toCRC32(v int64) (uint32, error) {
	if v < 0 || v > math.MaxUint32 {
		return 0, fmt.Errorf("invalid CRC32 value %d", v)
	}
	return uint32(v), nil
}
