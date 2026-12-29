package resourceapi

import (
	"errors"
	"fmt"
	"net/http"
)

var (
	// ErrInvalidServer indicates an unsupported or empty Server value.
	ErrInvalidServer = errors.New("invalid server")
	// ErrInvalidBuildVersion indicates a malformed or rejected build version string.
	ErrInvalidBuildVersion = errors.New("invalid build version")
	// ErrInvalidPatchVersion indicates a malformed patch version string.
	ErrInvalidPatchVersion = errors.New("invalid patch version")
	// ErrPatchVersionNotFound indicates the requested patch version is unavailable or mismatched.
	ErrPatchVersionNotFound = errors.New("patch version not found")
	// ErrResourceNotFound indicates the requested remote resource was not found or access was forbidden.
	ErrResourceNotFound = errors.New("resource not found")
	// ErrUnsupportedHashAlgorithm indicates an unrecognized HashAlgorithm value.
	ErrUnsupportedHashAlgorithm = errors.New("unsupported hash algorithm")
)

// HTTPStatusError describes an unexpected non-200 HTTP response returned by a
// resource endpoint. Status 403 and 404 unwrap to ErrResourceNotFound.
type HTTPStatusError struct {
	StatusCode int
	Target     string
}

// Error implements the error interface.
func (e *HTTPStatusError) Error() string {
	if e.Target != "" {
		return fmt.Sprintf("request %s failed with HTTP status %d", e.Target, e.StatusCode)
	}
	return fmt.Sprintf("request failed with HTTP status %d", e.StatusCode)
}

// Unwrap maps HTTP 403 and 404 statuses to ErrResourceNotFound.
func (e *HTTPStatusError) Unwrap() error {
	if e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusForbidden {
		return ErrResourceNotFound
	}
	return nil
}

// Retryable reports whether the HTTP status code represents a transient failure
// (429 Too Many Requests or 5xx Server Error in 500..599) that callers may retry.
func (e *HTTPStatusError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests ||
		(e.StatusCode >= http.StatusInternalServerError && e.StatusCode < 600)
}
