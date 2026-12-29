package rawdata_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/rawdata"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func TestExtractRejectsInvalidServerAndEmptyCatalog(t *testing.T) {
	t.Parallel()

	err := rawdata.Extract(context.Background(), rawdata.ExtractConfig{
		Server:    resourceapi.ServerUnknown,
		InputPath: t.TempDir(),
		OutputDir: t.TempDir(),
	})
	require.ErrorIs(t, err, resourceapi.ErrInvalidServer)

	err = rawdata.Extract(context.Background(), rawdata.ExtractConfig{
		Server:    resourceapi.ServerJapan,
		Catalog:   []resourceapi.Archive{},
		InputPath: t.TempDir(),
		OutputDir: t.TempDir(),
	})
	require.ErrorIs(t, err, rawdata.ErrCatalogMismatch)
}
