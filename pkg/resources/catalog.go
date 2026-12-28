package resources

import (
	"fmt"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/global"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/japan"
)

// ParseTableCatalog parses a raw TableCatalog.bytes payload for the given
// server into region-neutral archive metadata.
func ParseTableCatalog(server resourceapi.Server, data []byte) ([]resourceapi.Archive, error) {
	switch server {
	case resourceapi.ServerGlobal:
		tc, err := global.ParseTableCatalog(data)
		if err != nil {
			return nil, fmt.Errorf("failed to parse global table catalog: %w", err)
		}
		archives, err := tc.Archives()
		if err != nil {
			return nil, fmt.Errorf("failed to extract global table archives: %w", err)
		}
		return archives, nil
	case resourceapi.ServerJapan:
		tc, err := japan.ParseTableCatalog(data)
		if err != nil {
			return nil, fmt.Errorf("failed to parse japan table catalog: %w", err)
		}
		archives, err := tc.Archives()
		if err != nil {
			return nil, fmt.Errorf("failed to extract japan table archives: %w", err)
		}
		return archives, nil
	default:
		return nil, fmt.Errorf("unknown server: %s", server)
	}
}
