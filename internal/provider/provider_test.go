package provider_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func TestValidateBuildVersion(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"1.2", "1.2.3", "1.96.484093", "0.0.1"} {
		require.NoError(t, provider.ValidateBuildVersion(valid), "version=%q", valid)
	}

	for _, invalid := range []string{"", "1", "1.", ".1", "1..2", "1.2.3-beta", "<html>error</html>", " 1.2.3 "} {
		err := provider.ValidateBuildVersion(invalid)
		require.ErrorIs(t, err, resourceapi.ErrInvalidBuildVersion, "version=%q", invalid)
	}
}

func TestFetchLatestVersion(t *testing.T) {
	t.Parallel()

	t.Run("trims whitespace on valid body", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			_, _ = io.WriteString(w, " 1.2.3\n")
		}))
		defer srv.Close()

		got, err := provider.FetchLatestVersion(context.Background(), srv.Client(), srv.URL+"/version.txt")
		require.NoError(t, err)
		assert.Equal(t, "1.2.3", got)
	})

	t.Run("rejects invalid body", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>not found</html>")
		}))
		defer srv.Close()

		_, err := provider.FetchLatestVersion(context.Background(), srv.Client(), srv.URL+"/version.txt")
		require.ErrorIs(t, err, resourceapi.ErrInvalidBuildVersion)
	})

	t.Run("maps non-200 status to HTTPStatusError", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		_, err := provider.FetchLatestVersion(context.Background(), srv.Client(), srv.URL+"/version.txt")
		var statusErr *resourceapi.HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		assert.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
		assert.True(t, statusErr.Retryable())
	})
}

func TestGetBytesShortEmptyAndForbidden(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/short.bin":
			_, _ = io.WriteString(w, "hi")
		case "/empty.bin":
			w.WriteHeader(http.StatusOK)
		case "/forbidden.bin":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "no")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	shortBody, err := provider.GetBytes(ctx, srv.Client(), srv.URL+"/short.bin", "short.bin")
	require.NoError(t, err)
	assert.Equal(t, []byte("hi"), shortBody)

	emptyBody, err := provider.GetBytes(ctx, srv.Client(), srv.URL+"/empty.bin", "empty.bin")
	require.NoError(t, err)
	assert.Empty(t, emptyBody)

	forbiddenBody, err := provider.GetBytes(ctx, srv.Client(), srv.URL+"/forbidden.bin", "forbidden.bin")
	require.ErrorIs(t, err, resourceapi.ErrResourceNotFound)
	assert.Nil(t, forbiddenBody)
}

func TestGetStreamStatusMapping(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, "hello")
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/accepted":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	rc, size, err := provider.GetStream(ctx, srv.Client(), srv.URL+"/ok", "ok")
	require.NoError(t, err)
	defer rc.Close()
	assert.Equal(t, int64(5), size)
	body, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), body)

	for _, path := range []string{"/forbidden", "/missing"} {
		stream, _, statusErr := provider.GetStream(ctx, srv.Client(), srv.URL+path, path)
		assert.Nil(t, stream)
		require.ErrorIs(t, statusErr, resourceapi.ErrResourceNotFound)
	}

	stream, _, err := provider.GetStream(ctx, srv.Client(), srv.URL+"/accepted", "accepted")
	assert.Nil(t, stream)
	var httpErr *resourceapi.HTTPStatusError
	require.ErrorAs(t, err, &httpErr)
	assert.Equal(t, http.StatusAccepted, httpErr.StatusCode)
	assert.False(t, httpErr.Retryable())
}

func TestFilterResources(t *testing.T) {
	t.Parallel()

	input := []resourceapi.Resource{
		{Path: "images/z.png", Size: 2},
		{Path: "audio/a.mp3", Size: 3},
		{Path: "images/a.png", Size: 1},
	}

	got, err := provider.FilterResources(input, "images/**")
	require.NoError(t, err)
	assert.Equal(t, []resourceapi.Resource{
		{Path: "images/a.png", Size: 1},
		{Path: "images/z.png", Size: 2},
	}, got)

	_, err = provider.FilterResources(input, "[invalid")
	require.ErrorIs(t, err, doublestar.ErrBadPattern)
}

func TestBaseDirURLAndJoin(t *testing.T) {
	t.Parallel()

	base, err := provider.BaseDirURL("https://cdn.example.com/v123/resources.json")
	require.NoError(t, err)
	assert.Equal(t, "https://cdn.example.com/v123", base)
	assert.Equal(t, "https://cdn.example.com/v123/images/a.png", provider.JoinResourceURL(base, "/images/a.png"))

	_, err = provider.BaseDirURL("")
	require.Error(t, err)

	_, err = provider.BaseDirURL("/relative/only.json")
	require.Error(t, err)
}
