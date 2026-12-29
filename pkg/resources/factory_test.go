package resources_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/memorypack-go/v2"

	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNewClient(t *testing.T) {
	t.Parallel()

	t.Run("creates Global client with custom HTTP client", func(t *testing.T) {
		t.Parallel()
		hc := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("1.2.3\n")),
				}, nil
			}),
		}

		client, err := resources.NewClient(resourceapi.ServerGlobal, resources.WithHTTPClient(hc))
		require.NoError(t, err)
		require.NotNil(t, client)
		assert.Equal(t, resourceapi.ServerGlobal, client.Server())

		ver, err := client.LatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "1.2.3", ver)
	})

	t.Run("creates Japan client and ignores nil option/client", func(t *testing.T) {
		t.Parallel()
		client, err := resources.NewClient(resourceapi.ServerJapan, nil, resources.WithHTTPClient(nil))
		require.NoError(t, err)
		require.NotNil(t, client)
		assert.Equal(t, resourceapi.ServerJapan, client.Server())
	})

	t.Run("returns ErrInvalidServer for unknown server", func(t *testing.T) {
		t.Parallel()
		client, err := resources.NewClient(resourceapi.ServerUnknown)
		require.ErrorIs(t, err, resources.ErrInvalidServer)
		assert.Contains(t, err.Error(), "unknown server")
		assert.Nil(t, client)
	})
}

func TestParseTableCatalogJapan(t *testing.T) {
	t.Parallel()

	tc := provider.JapanTableCatalog{
		TableBundles: map[string]provider.JapanTableBundle{
			"rootmotion.zip": {
				Path:     "RootMotion.zip",
				Bytes:    120,
				Crc:      0x01020304,
				Includes: []string{"rawdata/rootmotion/run.bytes"},
			},
		},
		TablePatchPack: map[string]provider.JapanTablePatchPack{
			"TablePatchPack_GroundGrid_00.zip": {
				Name: "TablePatchPack_GroundGrid_00.zip",
				Size: 512,
				Crc:  0x007beaac,
				BundleFiles: []provider.JapanTableBundle{
					{
						Path:     "rb_01_EN0015_p01_d.zip",
						Bytes:    256,
						Crc:      0x12345678,
						Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
					},
				},
			},
		},
	}
	raw, err := memorypack.Serialize(&tc)
	require.NoError(t, err)

	archives, err := resources.ParseTableCatalog(resourceapi.ServerJapan, raw)
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Archive{
		{
			Name:     "RootMotion.zip",
			Size:     120,
			CRC32:    0x01020304,
			Includes: []string{"rawdata/rootmotion/run.bytes"},
		},
		{
			Name:  "TablePatchPack_GroundGrid_00.zip",
			Size:  512,
			CRC32: 0x007beaac,
			Inner: []resourceapi.Archive{
				{
					Name:     "rb_01_EN0015_p01_d.zip",
					Size:     256,
					CRC32:    0x12345678,
					Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
				},
			},
		},
	}, archives)
}

func TestParseTableCatalogGlobalAndErrors(t *testing.T) {
	t.Parallel()

	tc := provider.GlobalTableCatalog{
		TableBundles: map[string]provider.GlobalTableBundle{
			"hod.zip": {
				Path:       "hod.zip",
				Crc:        0x00abcdef,
				IsPrologue: false,
				Includes:   []string{"rawdata/ground/grid/hod.bytes"},
			},
		},
	}
	raw, err := memorypack.Serialize(&tc)
	require.NoError(t, err)

	archives, err := resources.ParseTableCatalog(resourceapi.ServerGlobal, raw)
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Archive{
		{
			Name:     "hod.zip",
			CRC32:    0x00abcdef,
			Includes: []string{"rawdata/ground/grid/hod.bytes"},
		},
	}, archives)

	badArchives, err := resources.ParseTableCatalog(resourceapi.ServerUnknown, []byte{0x02})
	require.ErrorIs(t, err, resources.ErrInvalidServer)
	assert.Contains(t, err.Error(), "unknown server")
	assert.Nil(t, badArchives)

	_, err = resources.ParseTableCatalog(resourceapi.ServerJapan, []byte{0x02, 0x01})
	require.Error(t, err)

	_, err = resources.ParseTableCatalog(resourceapi.ServerGlobal, []byte{0x02, 0x01})
	require.Error(t, err)
}
