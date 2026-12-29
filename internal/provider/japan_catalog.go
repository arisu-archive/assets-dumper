package provider

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	japanTableCatalogPath       = "TableBundles/TableCatalog.bytes"
	japanMediaCatalogPath       = "MediaResources/Catalog/MediaCatalog.bytes"
	japanBundleDownloadInfoPath = "Android_PatchPack/BundlePackingInfo.json"
)

// JapanMediaType identifies the media category of a JapanMediaBundle.
type JapanMediaType int32

const (
	// JapanMediaTypeNone indicates an unspecified media type.
	JapanMediaTypeNone JapanMediaType = iota
	// JapanMediaTypeAudio indicates an audio asset.
	JapanMediaTypeAudio
	// JapanMediaTypeVideo indicates a video asset.
	JapanMediaTypeVideo
	// JapanMediaTypeTexture indicates a texture asset.
	JapanMediaTypeTexture
)

// JapanMediaCatalog models the MemoryPack-encoded Japan MediaCatalog.bytes payload.
type JapanMediaCatalog struct {
	MediaBundles map[string]JapanMediaBundle `json:"MediaBundles"`
}

// JapanMediaBundle models a single media entry inside JapanMediaCatalog.
type JapanMediaBundle struct {
	Path            string         `json:"Path"`
	FileName        string         `json:"FileName"`
	Bytes           int64          `json:"Bytes"`
	Crc             int64          `json:"Crc"`
	IsPrologue      bool           `json:"IsPrologue"`
	IsSplitDownload bool           `json:"IsSplitDownload"`
	MediaType       JapanMediaType `json:"MediaType"`
}

// JapanTableCatalog models the MemoryPack-encoded Japan TableCatalog.bytes payload.
type JapanTableCatalog struct {
	TableBundles   map[string]JapanTableBundle    `json:"TableBundles"`
	TablePatchPack map[string]JapanTablePatchPack `json:"TablePatchPack"`
}

// JapanTablePatchPack models an outer patch pack archive wrapping inner JapanTableBundles.
type JapanTablePatchPack struct {
	Name        string             `json:"Name"`
	Size        int64              `json:"Size"`
	Crc         int64              `json:"Crc"`
	IsPrologue  bool               `json:"IsPrologue"`
	BundleFiles []JapanTableBundle `json:"BundleFiles"`
}

// JapanTableBundle models a single Japan table bundle archive entry.
type JapanTableBundle struct {
	Path            string   `json:"Path"`
	Bytes           int64    `json:"Bytes"`
	Crc             int64    `json:"Crc"`
	IsInBuild       bool     `json:"IsInBuild"`
	IsChanged       bool     `json:"IsChanged"`
	IsPrologue      bool     `json:"IsPrologue"`
	IsSplitDownload bool     `json:"IsSplitDownload"`
	Includes        []string `json:"Includes"`
}

// JapanBundleDownloadInfo models Japan Android_PatchPack/BundlePackingInfo.json.
type JapanBundleDownloadInfo struct {
	Milestone      string           `json:"Milestone"`
	PatchVersion   int64            `json:"PatchVersion"`
	FullPatchPacks []JapanPatchPack `json:"FullPatchPacks"`
}

// JapanPatchPack describes a full Android asset bundle patch pack.
type JapanPatchPack struct {
	PackName        string            `json:"PackName"`
	PackSize        int64             `json:"PackSize"`
	Crc             int64             `json:"Crc"`
	IsPrologue      bool              `json:"IsPrologue"`
	IsSplitDownload bool              `json:"IsSplitDownload"`
	BundleFiles     []JapanBundleFile `json:"BundleFiles"`
	hasCRC          bool
}

// UnmarshalJSON decodes a JapanPatchPack while tracking whether Crc was explicitly present in JSON.
func (p *JapanPatchPack) UnmarshalJSON(data []byte) error {
	type wire struct {
		PackName        string            `json:"PackName"`
		PackSize        int64             `json:"PackSize"`
		Crc             *int64            `json:"Crc"`
		IsPrologue      bool              `json:"IsPrologue"`
		IsSplitDownload bool              `json:"IsSplitDownload"`
		BundleFiles     []JapanBundleFile `json:"BundleFiles"`
	}
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return fmt.Errorf("unmarshal japan patch pack: %w", err)
	}
	p.PackName = w.PackName
	p.PackSize = w.PackSize
	p.IsPrologue = w.IsPrologue
	p.IsSplitDownload = w.IsSplitDownload
	p.BundleFiles = w.BundleFiles
	if w.Crc != nil {
		p.Crc = *w.Crc
		p.hasCRC = true
	} else {
		p.Crc = 0
		p.hasCRC = false
	}
	return nil
}

// JapanBundleFile describes an asset bundle file inside a JapanPatchPack.
type JapanBundleFile struct {
	Name            string `json:"Name"`
	Size            int64  `json:"Size"`
	Crc             int64  `json:"Crc"`
	IsPrologue      bool   `json:"IsPrologue"`
	IsSplitDownload bool   `json:"IsSplitDownload"`
}

// ParseJapanTableCatalog deserializes a Japan TableCatalog.bytes payload.
func ParseJapanTableCatalog(data []byte) (*JapanTableCatalog, error) {
	if len(data) == 0 {
		return nil, errors.New("table catalog data is empty")
	}

	var tableCatalog JapanTableCatalog
	if err := memorypack.Deserialize(data, &tableCatalog); err != nil {
		return nil, fmt.Errorf("unmarshal table catalog: %w", err)
	}

	return &tableCatalog, nil
}

// Archives converts the JapanTableCatalog into region-neutral archive metadata.
func (tc *JapanTableCatalog) Archives() ([]resourceapi.Archive, error) {
	if tc == nil {
		return nil, nil
	}

	lookup := tc.buildIncludesLookup()
	archives := make([]resourceapi.Archive, 0, len(tc.TableBundles)+len(tc.TablePatchPack))

	for _, key := range sortedMapKeys(tc.TableBundles) {
		bundle := tc.TableBundles[key]
		name := bundle.Path
		if name == "" {
			name = key
		}
		archive, err := japanTableBundleToArchive(name, bundle, bundle.Includes)
		if err != nil {
			return nil, fmt.Errorf("invalid table bundle %q: %w", name, err)
		}
		archives = append(archives, archive)
	}

	for _, key := range sortedMapKeys(tc.TablePatchPack) {
		pack := tc.TablePatchPack[key]
		packName := pack.Name
		if packName == "" {
			packName = key
		}
		packArchive, err := japanTablePatchPackToArchive(packName, pack, lookup)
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

type japanIncludesLookup struct {
	byExact map[string][]string
	byLower map[string][]string
}

func (tc *JapanTableCatalog) buildIncludesLookup() japanIncludesLookup {
	lookup := japanIncludesLookup{
		byExact: make(map[string][]string, len(tc.TableBundles)),
		byLower: make(map[string][]string, len(tc.TableBundles)),
	}
	for _, key := range sortedMapKeys(tc.TableBundles) {
		bundle := tc.TableBundles[key]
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

func (l japanIncludesLookup) find(name string) []string {
	if found, ok := l.byExact[name]; ok {
		return found
	}
	return l.byLower[strings.ToLower(name)]
}

func japanTablePatchPackToArchive(
	packName string,
	pack JapanTablePatchPack,
	lookup japanIncludesLookup,
) (resourceapi.Archive, error) {
	if pack.Size < 0 {
		return resourceapi.Archive{}, fmt.Errorf("negative size %d", pack.Size)
	}
	packCRC, err := ToCRC32(pack.Crc)
	if err != nil {
		return resourceapi.Archive{}, fmt.Errorf("invalid patch pack CRC32: %w", err)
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
		innerArchive, innerErr := japanTableBundleToArchive(bf.Path, bf, includes)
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

func japanTableBundleToArchive(name string, bundle JapanTableBundle, includes []string) (resourceapi.Archive, error) {
	if bundle.Bytes < 0 {
		return resourceapi.Archive{}, fmt.Errorf("negative size %d", bundle.Bytes)
	}
	crc, err := ToCRC32(bundle.Crc)
	if err != nil {
		return resourceapi.Archive{}, fmt.Errorf("invalid table bundle CRC32: %w", err)
	}
	return resourceapi.Archive{
		Name:     name,
		Size:     bundle.Bytes,
		CRC32:    crc,
		Includes: slices.Clone(includes),
	}, nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
