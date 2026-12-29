package resources

import (
	"fmt"

	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// ParseTableCatalog parses a raw TableCatalog.bytes payload for the given
// server into region-neutral archive metadata.
func ParseTableCatalog(server resourceapi.Server, data []byte) ([]resourceapi.Archive, error) {
	switch server {
	case resourceapi.ServerGlobal:
		tc, err := provider.ParseGlobalTableCatalog(data)
		if err != nil {
			return nil, fmt.Errorf("parse global table catalog: %w", err)
		}
		archives, err := tc.Archives()
		if err != nil {
			return nil, fmt.Errorf("extract global table archives: %w", err)
		}
		return archives, nil
	case resourceapi.ServerJapan:
		tc, err := provider.ParseJapanTableCatalog(data)
		if err != nil {
			return nil, fmt.Errorf("parse japan table catalog: %w", err)
		}
		archives, err := tc.Archives()
		if err != nil {
			return nil, fmt.Errorf("extract japan table archives: %w", err)
		}
		return archives, nil
	default:
		return nil, fmt.Errorf("%w: unknown server %q", resourceapi.ErrInvalidServer, server)
	}
}
