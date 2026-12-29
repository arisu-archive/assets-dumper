package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// ValidateBuildVersion checks that version is a non-empty dot-separated numeric
// build version matching ^[0-9]+(\.[0-9]+)+$.
func ValidateBuildVersion(version string) error {
	if version == "" {
		return fmt.Errorf("%w: empty version", resourceapi.ErrInvalidBuildVersion)
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return fmt.Errorf("%w: %q", resourceapi.ErrInvalidBuildVersion, version)
	}
	for _, part := range parts {
		if part == "" {
			return fmt.Errorf("%w: %q", resourceapi.ErrInvalidBuildVersion, version)
		}
		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return fmt.Errorf("%w: %q", resourceapi.ErrInvalidBuildVersion, version)
			}
		}
	}
	return nil
}

// FetchLatestVersion downloads a plain-text version file, trims whitespace,
// and validates it against ValidateBuildVersion.
func FetchLatestVersion(ctx context.Context, hc *http.Client, versionURL string) (string, error) {
	body, err := GetBytes(ctx, hc, versionURL, versionURL)
	if err != nil {
		return "", fmt.Errorf("fetch latest version: %w", err)
	}
	version := strings.TrimSpace(string(body))
	if validErr := ValidateBuildVersion(version); validErr != nil {
		return "", fmt.Errorf("invalid version body: %w", validErr)
	}
	return version, nil
}

// ValidateGlob validates filter as a doublestar glob pattern.
func ValidateGlob(filter string) error {
	if !doublestar.ValidatePattern(filter) {
		return fmt.Errorf("invalid filter pattern %q: %w", filter, doublestar.ErrBadPattern)
	}
	return nil
}

// FilterResources filters resources using a doublestar glob pattern and returns
// matching entries sorted deterministically by Path.
func FilterResources(resources []resourceapi.Resource, filter string) ([]resourceapi.Resource, error) {
	if err := ValidateGlob(filter); err != nil {
		return nil, err
	}

	filtered := make([]resourceapi.Resource, 0, len(resources))
	for _, res := range resources {
		matches, err := doublestar.Match(filter, res.Path)
		if err != nil {
			return nil, fmt.Errorf("match resource %q: %w", res.Path, err)
		}
		if matches {
			filtered = append(filtered, res)
		}
	}

	slices.SortFunc(filtered, func(a, b resourceapi.Resource) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return filtered, nil
}

// BaseDirURL parses rawURL and strips its final path segment (filename),
// returning the directory base URL without a trailing slash.
func BaseDirURL(rawURL string) (string, error) {
	if rawURL == "" {
		return "", errors.New("parse base directory URL: empty URL")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse URL %q: %w", rawURL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid URL %q: missing scheme or host", rawURL)
	}
	dir, _ := path.Split(parsed.Path)
	parsed.Path = dir
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimSuffix(parsed.String(), "/"), nil
}

// JoinResourceURL appends resourcePath to baseURL with a single slash separator.
func JoinResourceURL(baseURL, resourcePath string) string {
	return strings.TrimSuffix(baseURL, "/") + "/" + strings.TrimPrefix(resourcePath, "/")
}

// NormalizeSlashPath converts backslashes to forward slashes in a manifest path.
func NormalizeSlashPath(raw string) string {
	return strings.ReplaceAll(raw, `\`, "/")
}

// ToCRC32 validates v fits in uint32 and converts it.
func ToCRC32(v int64) (uint32, error) {
	if v < 0 || v > math.MaxUint32 {
		return 0, fmt.Errorf("invalid CRC32 value %d", v)
	}
	return uint32(v), nil
}
