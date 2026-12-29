package resourceapi_test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"hash/crc32"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func TestHashAlgorithm(t *testing.T) {
	t.Parallel()

	t.Run("validity", func(t *testing.T) {
		t.Parallel()
		assert.True(t, resourceapi.HashAlgorithmNone.IsValid())
		assert.True(t, resourceapi.HashAlgorithmMD5.IsValid())
		assert.True(t, resourceapi.HashAlgorithmCRC32.IsValid())
		assert.False(t, resourceapi.HashAlgorithm("sha256").IsValid())
	})

	t.Run("md5 digest", func(t *testing.T) {
		t.Parallel()
		payload := []byte("blue-archive-global-asset")
		wantSum := md5.Sum(payload)
		want := hex.EncodeToString(wantSum[:])

		got, err := resourceapi.HashAlgorithmMD5.ComputeReader(bytes.NewReader(payload))
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("crc32 digest preserves leading zeros", func(t *testing.T) {
		t.Parallel()
		// Find a small payload whose IEEE CRC32 has a leading zero nibble (< 0x10000000).
		var payload []byte
		var want string
		for i := range 1000 {
			cand := []byte{byte(i), byte(i >> 8), 'z'}
			sum := crc32.ChecksumIEEE(cand)
			if sum < 0x10000000 {
				payload = cand
				h := crc32.NewIEEE()
				_, _ = h.Write(cand)
				want = hex.EncodeToString(h.Sum(nil))
				break
			}
		}
		require.NotEmpty(t, payload)
		require.Len(t, want, 8)
		require.True(t, strings.HasPrefix(want, "0"))

		got, err := resourceapi.HashAlgorithmCRC32.ComputeReader(bytes.NewReader(payload))
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("unsupported algorithm errors", func(t *testing.T) {
		t.Parallel()
		_, err := resourceapi.HashAlgorithmNone.NewHash()
		require.ErrorIs(t, err, resourceapi.ErrUnsupportedHashAlgorithm)

		_, err = resourceapi.HashAlgorithm("sha1").NewHash()
		require.ErrorIs(t, err, resourceapi.ErrUnsupportedHashAlgorithm)
	})
}

func TestResourceMatchesFileSuccess(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	payload := []byte("asset-payload-contents")
	filePath := filepath.Join(dir, "asset.bin")
	require.NoError(t, os.WriteFile(filePath, payload, 0o644))

	md5Digest, err := resourceapi.HashAlgorithmMD5.ComputeReader(bytes.NewReader(payload))
	require.NoError(t, err)
	crcDigest, err := resourceapi.HashAlgorithmCRC32.ComputeReader(bytes.NewReader(payload))
	require.NoError(t, err)

	t.Run("case-insensitive MD5 match", func(t *testing.T) {
		t.Parallel()
		res := resourceapi.Resource{
			Path:          "asset.bin",
			Size:          int64(len(payload)),
			Hash:          strings.ToUpper(md5Digest),
			HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}
		assert.True(t, res.HasHash())
		assert.True(t, res.VerifyHash(md5Digest))

		ok, matchErr := res.MatchesFile(filePath)
		require.NoError(t, matchErr)
		assert.True(t, ok)
	})

	t.Run("case-insensitive CRC32 match", func(t *testing.T) {
		t.Parallel()
		res := resourceapi.Resource{
			Path:          "asset.bin",
			Size:          int64(len(payload)),
			Hash:          strings.ToUpper(crcDigest),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		}
		ok, matchErr := res.MatchesFile(filePath)
		require.NoError(t, matchErr)
		assert.True(t, ok)
	})

	t.Run("regular empty file matches zero CRC32", func(t *testing.T) {
		t.Parallel()
		emptyPath := filepath.Join(dir, "empty.bin")
		require.NoError(t, os.WriteFile(emptyPath, nil, 0o644))
		res := resourceapi.Resource{
			Path:          "empty.bin",
			Size:          0,
			Hash:          "00000000",
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		}
		ok, matchErr := res.MatchesFile(emptyPath)
		require.NoError(t, matchErr)
		assert.True(t, ok)
	})
}

func TestResourceMatchesFileRejections(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	payload := []byte("asset-payload-contents")
	filePath := filepath.Join(dir, "asset.bin")
	require.NoError(t, os.WriteFile(filePath, payload, 0o644))

	md5Digest, err := resourceapi.HashAlgorithmMD5.ComputeReader(bytes.NewReader(payload))
	require.NoError(t, err)

	sz := int64(len(payload))
	cases := []struct {
		name string
		path string
		res  resourceapi.Resource
	}{
		{"size mismatch", filePath, resourceapi.Resource{
			Path: "asset.bin", Size: sz + 1, Hash: md5Digest, HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}},
		{"corrupted content same size", filePath, resourceapi.Resource{
			Path: "asset.bin", Size: sz, Hash: strings.Repeat("0", 32), HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}},
		{"missing file", filepath.Join(dir, "missing.bin"), resourceapi.Resource{
			Path: "missing.bin", Size: 10, Hash: md5Digest, HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}},
		{"directory target", dir, resourceapi.Resource{
			Path: "dir", Hash: md5Digest, HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}},
		{"non-regular device /dev/null rejected", os.DevNull, resourceapi.Resource{
			Path: "empty.bin", Size: 0, Hash: "00000000", HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		}},
		{"empty hash skips cache match", filePath, resourceapi.Resource{
			Path: "asset.bin", Size: sz, HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ok, matchErr := tc.res.MatchesFile(tc.path)
			require.NoError(t, matchErr)
			assert.False(t, ok)
		})
	}
}

func TestHTTPStatusError(t *testing.T) {
	t.Parallel()

	notFound := &resourceapi.HTTPStatusError{StatusCode: http.StatusNotFound, Target: "a.zip"}
	require.ErrorIs(t, notFound, resourceapi.ErrResourceNotFound)
	assert.False(t, notFound.Retryable())
	assert.Contains(t, notFound.Error(), "a.zip")
	assert.Contains(t, notFound.Error(), "404")

	forbidden := &resourceapi.HTTPStatusError{StatusCode: http.StatusForbidden}
	require.ErrorIs(t, forbidden, resourceapi.ErrResourceNotFound)
	assert.False(t, forbidden.Retryable())

	rateLimited := &resourceapi.HTTPStatusError{StatusCode: http.StatusTooManyRequests, Target: "b.zip"}
	require.NotErrorIs(t, rateLimited, resourceapi.ErrResourceNotFound)
	assert.True(t, rateLimited.Retryable())

	unavailable := &resourceapi.HTTPStatusError{StatusCode: http.StatusServiceUnavailable, Target: "c.zip"}
	require.NotErrorIs(t, unavailable, resourceapi.ErrResourceNotFound)
	assert.True(t, unavailable.Retryable())

	assert.True(t, (&resourceapi.HTTPStatusError{StatusCode: http.StatusInternalServerError}).Retryable())
	assert.True(t, (&resourceapi.HTTPStatusError{StatusCode: 599}).Retryable())
	assert.False(t, (&resourceapi.HTTPStatusError{StatusCode: 499}).Retryable())
	assert.False(t, (&resourceapi.HTTPStatusError{StatusCode: 600}).Retryable())

	badReq := &resourceapi.HTTPStatusError{StatusCode: http.StatusBadRequest}
	assert.False(t, badReq.Retryable())
}

func TestCatalogAndArchiveClone(t *testing.T) {
	t.Parallel()

	assert.True(t, resourceapi.CatalogTypeTableBundle.IsValid())
	assert.True(t, resourceapi.CatalogTypeMediaResources.IsValid())
	assert.True(t, resourceapi.CatalogTypeBundleDownloadInfo.IsValid())
	assert.False(t, resourceapi.CatalogType("Other").IsValid())

	origCat := resourceapi.Catalog{
		Type: resourceapi.CatalogTypeBundleDownloadInfo,
		Ext:  ".bytes",
		Data: []byte{1, 2, 3},
	}
	clonedCat := origCat.Clone()
	clonedCat.Data[0] = 99
	assert.Equal(t, byte(1), origCat.Data[0])

	assert.Nil(t, resourceapi.CloneArchives(nil))
	empty := resourceapi.CloneArchives([]resourceapi.Archive{})
	require.NotNil(t, empty)
	assert.Empty(t, empty)

	origArchives := []resourceapi.Archive{
		{
			Name:     "outer.zip",
			Size:     100,
			CRC32:    0xdeadbeef,
			Includes: []string{"a.bytes"},
			Inner: []resourceapi.Archive{
				{Name: "inner.zip", Includes: []string{"b.bytes"}},
			},
		},
	}
	cloned := resourceapi.CloneArchives(origArchives)
	cloned[0].Includes[0] = "mutated"
	cloned[0].Inner[0].Includes[0] = "mutated-inner"
	assert.Equal(t, "a.bytes", origArchives[0].Includes[0])
	assert.Equal(t, "b.bytes", origArchives[0].Inner[0].Includes[0])
}
