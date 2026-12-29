package resources

import "github.com/arisu-archive/assets-dumper/pkg/resourceapi"

var (
	// ErrInvalidServer indicates an unsupported or empty Server value.
	ErrInvalidServer = resourceapi.ErrInvalidServer
	// ErrInvalidBuildVersion indicates a malformed or rejected build version string.
	ErrInvalidBuildVersion = resourceapi.ErrInvalidBuildVersion
	// ErrInvalidPatchVersion indicates a malformed patch version string.
	ErrInvalidPatchVersion = resourceapi.ErrInvalidPatchVersion
	// ErrPatchVersionNotFound indicates the requested patch version is unavailable or mismatched.
	ErrPatchVersionNotFound = resourceapi.ErrPatchVersionNotFound
	// ErrResourceNotFound indicates the requested remote resource was not found or access was forbidden.
	ErrResourceNotFound = resourceapi.ErrResourceNotFound
)
