package resourceapi

import (
	"crypto/md5" //nolint:gosec // MD5 is mandated by the Global asset manifest format.
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"strings"
)

// HashAlgorithm identifies the checksum algorithm used for a Resource.Hash value.
type HashAlgorithm string

const (
	// HashAlgorithmNone indicates no checksum algorithm is associated with the resource.
	HashAlgorithmNone HashAlgorithm = ""
	// HashAlgorithmMD5 identifies lowercase/case-insensitive hex-encoded MD5 checksums (Global).
	HashAlgorithmMD5 HashAlgorithm = "md5"
	// HashAlgorithmCRC32 identifies lowercase/case-insensitive hex-encoded IEEE CRC32 checksums (Japan).
	HashAlgorithmCRC32 HashAlgorithm = "crc32"
)

// IsValid reports whether a is a known HashAlgorithm (including HashAlgorithmNone).
func (a HashAlgorithm) IsValid() bool {
	switch a {
	case HashAlgorithmNone, HashAlgorithmMD5, HashAlgorithmCRC32:
		return true
	default:
		return false
	}
}

// NewHash constructs a fresh streaming hash.Hash for the algorithm.
// It returns ErrUnsupportedHashAlgorithm for HashAlgorithmNone or unknown values.
func (a HashAlgorithm) NewHash() (hash.Hash, error) {
	switch a {
	case HashAlgorithmMD5:
		return md5.New(), nil //nolint:gosec // MD5 is mandated by the Global asset manifest format.
	case HashAlgorithmCRC32:
		return crc32.NewIEEE(), nil
	case HashAlgorithmNone:
		return nil, fmt.Errorf("%w: empty algorithm", ErrUnsupportedHashAlgorithm)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedHashAlgorithm, a)
	}
}

// ComputeReader streams r through the hash algorithm and returns its lowercase hex digest.
func (a HashAlgorithm) ComputeReader(r io.Reader) (string, error) {
	h, err := a.NewHash()
	if err != nil {
		return "", err
	}
	if _, copyErr := io.Copy(h, r); copyErr != nil {
		return "", fmt.Errorf("compute %s hash: %w", a, copyErr)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Target specifies the desired game build and patch version for Client.Resolve.
// Empty fields resolve to the latest published version on the server.
type Target struct {
	Version      string
	PatchVersion string
}

// Resource describes a downloadable asset entry from a release or delta manifest.
type Resource struct {
	Path          string        `json:"path"`
	Size          int64         `json:"size"`
	Hash          string        `json:"hash"`
	HashAlgorithm HashAlgorithm `json:"hash_algorithm,omitempty"`
}

// HasHash reports whether r carries a non-empty manifest hash with an algorithm.
func (r Resource) HasHash() bool {
	return r.Hash != "" && r.HashAlgorithm != HashAlgorithmNone
}

// VerifyHash compares an actual hex-encoded digest against r.Hash case-insensitively.
func (r Resource) VerifyHash(actualHex string) bool {
	if r.Hash == "" || actualHex == "" {
		return false
	}
	return strings.EqualFold(actualHex, r.Hash)
}

// MatchesFile reports whether fullPath exists as a regular file whose size (when
// r.Size > 0) and computed checksum match r. A missing file or a Resource without
// a hash returns (false, nil).
func (r Resource) MatchesFile(fullPath string) (bool, error) {
	if !r.HasHash() {
		return false, nil
	}

	info, err := os.Stat(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat %q: %w", fullPath, err)
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	if r.Size > 0 && info.Size() != r.Size {
		return false, nil
	}

	f, openErr := os.Open(fullPath)
	if openErr != nil {
		return false, fmt.Errorf("open %q: %w", fullPath, openErr)
	}
	defer f.Close()

	actual, hashErr := r.HashAlgorithm.ComputeReader(f)
	if hashErr != nil {
		return false, fmt.Errorf("hash %q: %w", fullPath, hashErr)
	}
	return r.VerifyHash(actual), nil
}
