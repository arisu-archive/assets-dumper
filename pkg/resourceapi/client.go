package resourceapi

import (
	"context"
	"io"
)

// Client resolves immutable game releases and queries latest version metadata
// for a single service region. All methods are safe for concurrent use.
type Client interface {
	// Server returns the service region targeted by this client.
	Server() Server
	// LatestVersion returns the latest published client build version without
	// querying patch metadata.
	LatestVersion(ctx context.Context) (string, error)
	// Resolve locks a target build and patch version into an immutable Release.
	// Empty Target fields resolve to the latest published version/patch.
	// When Target.PatchVersion is pinned and does not match the server's active
	// patch, Resolve fails closed with ErrPatchVersionNotFound.
	Resolve(ctx context.Context, target Target) (Release, error)
}

// ResourceSource is the read-only resource listing and download contract shared
// by both full Releases and differential Deltas. Implementations must be safe
// for concurrent use.
type ResourceSource interface {
	// ListResources returns resources whose paths match the doublestar glob filter.
	ListResources(ctx context.Context, filter string) ([]Resource, error)
	// DownloadResource opens a streaming body for resourcePath and returns the
	// stream alongside its declared Content-Length (-1 if unknown).
	DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error)
}

// Release is an immutable, concurrency-safe snapshot of a resolved game build
// and patch version. Region implementations that support differential patches
// (Global) additionally implement DeltaSource.
type Release interface {
	ResourceSource
	// Server returns the service region of this release.
	Server() Server
	// Version returns the resolved client build version (for example "1.2.3").
	Version() string
	// PatchVersion returns the resolved patch identifier.
	PatchVersion() string
	// GetCatalog fetches and serializes the requested catalog bundle.
	GetCatalog(ctx context.Context, catalogType CatalogType) (Catalog, error)
	// DownloadApplication opens a stream for the client application package.
	DownloadApplication(ctx context.Context) (io.ReadCloser, int64, error)
}

// DeltaSource is an optional interface implemented by Release values that
// publish differential patch manifests from earlier patch versions (Global).
// Japan releases do not implement DeltaSource.
type DeltaSource interface {
	// AvailableFromPatches returns the sorted list of source patch versions
	// available to upgrade into this release.
	AvailableFromPatches() []string
	// Delta returns an immutable Delta for upgrading from fromPatch to this
	// release. An empty fromPatch selects the lexicographically first available
	// non-empty source patch. Invalid or unavailable source patches return an
	// error without panicking.
	Delta(fromPatch string) (Delta, error)
}

// Delta is an immutable, concurrency-safe view of differential patch resources
// upgrading from a specific source patch version to its parent Release.
type Delta interface {
	ResourceSource
	// FromPatch returns the source patch version this delta upgrades from.
	FromPatch() string
	// ToPatch returns the target Release patch version this delta upgrades to.
	ToPatch() string
}
