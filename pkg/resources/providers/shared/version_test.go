package shared_test

import (
	"errors"
	"testing"

	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/shared"
)

func TestParseGameVersion(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "standard with trailing newline", raw: "1.75.479435\n", want: "1.75.479435"},
		{name: "standard plain", raw: "1.2.3", want: "1.2.3"},
		{name: "surrounding whitespace and crlf", raw: "  1.96.484093 \r\n", want: "1.96.484093"},
		{name: "two segments", raw: "1.2", want: "1.2"},
		{name: "four segments", raw: "1.2.3.4", want: "1.2.3.4"},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := shared.ParseGameVersion(tc.raw)
			if err != nil {
				t.Fatalf("ParseGameVersion(%q) returned unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseGameVersion(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "cloudflare 522 body", raw: "error code: 522"},
		{name: "html error page", raw: "<html><body><h1>522 Connection timed out</h1></body></html>"},
		{name: "empty", raw: ""},
		{name: "whitespace only", raw: "  \r\n\t "},
		{name: "single number without dot", raw: "1"},
		{name: "leading v prefix", raw: "v1.2.3"},
		{name: "prerelease suffix", raw: "1.2.3-beta"},
		{name: "trailing dot", raw: "1.2."},
		{name: "leading dot", raw: ".1.2"},
		{name: "double dot", raw: "1..2"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := shared.ParseGameVersion(tc.raw)
			if err == nil {
				t.Fatalf("ParseGameVersion(%q) = %q, want error", tc.raw, got)
			}
			if got != "" {
				t.Fatalf("ParseGameVersion(%q) returned non-empty version %q on error", tc.raw, got)
			}
			if !errors.Is(err, shared.ErrInvalidGameVersion) {
				t.Fatalf("ParseGameVersion(%q) error = %v, want errors.Is(_, ErrInvalidGameVersion)", tc.raw, err)
			}
		})
	}
}
