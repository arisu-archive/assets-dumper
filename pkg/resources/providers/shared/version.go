package shared

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidGameVersion indicates that a fetched game version string does not match the dotted-numeric format.
var ErrInvalidGameVersion = errors.New("invalid game version")

var gameVersionRegex = regexp.MustCompile(`^[0-9]+(\.[0-9]+)+$`)

// ParseGameVersion trims surrounding whitespace and validates that raw matches a dotted-numeric game version.
func ParseGameVersion(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !gameVersionRegex.MatchString(trimmed) {
		return "", fmt.Errorf("%w: %q", ErrInvalidGameVersion, trimmed)
	}
	return trimmed, nil
}
