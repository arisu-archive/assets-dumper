package resourceapi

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
