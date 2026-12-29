package resourceapi

import "slices"

// Archive describes a table archive entry parsed from a region-specific
// TableCatalog. For nested patch packs (such as Japan's TablePatchPack),
// Inner contains the archive entries packed inside this outer archive.
type Archive struct {
	Name     string
	Size     int64
	CRC32    uint32
	Includes []string
	Inner    []Archive
}

// Clone returns a deep copy of a, preserving nil-vs-empty slice distinctions.
func (a Archive) Clone() Archive {
	return Archive{
		Name:     a.Name,
		Size:     a.Size,
		CRC32:    a.CRC32,
		Includes: slices.Clone(a.Includes),
		Inner:    CloneArchives(a.Inner),
	}
}

// CloneArchives returns a deep copy of archives, preserving nil-vs-empty slices.
func CloneArchives(archives []Archive) []Archive {
	if archives == nil {
		return nil
	}
	out := make([]Archive, len(archives))
	for i, a := range archives {
		out[i] = a.Clone()
	}
	return out
}
