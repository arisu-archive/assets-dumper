package atomicfile

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

const (
	// DirPerm is the default permission mode for created directories.
	DirPerm = 0o755
	// FilePerm is the default permission mode for atomically created files.
	FilePerm = 0o644

	tempRandomBytes = 8
	tempMaxAttempts = 16
)

var (
	// ErrUnsafePath indicates a relative path or extension fails containment checks.
	ErrUnsafePath = errors.New("unsafe relative path")
	// ErrDestinationCollision indicates two outputs collide case-insensitively on the same path.
	ErrDestinationCollision = errors.New("case-insensitive destination path collision")
	// ErrTargetIsDirectory indicates the atomic write destination is an existing directory.
	ErrTargetIsDirectory = errors.New("target path is a directory")
)

// OpenRoot ensures dir exists and opens an os.Root confined to dir.
func OpenRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return nil, fmt.Errorf("create root directory %q: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open root %q: %w", dir, err)
	}
	return root, nil
}

// OpenSubRoot validates relDir, ensures it exists under root, and opens a child os.Root.
func OpenSubRoot(root *os.Root, relDir string) (*os.Root, error) {
	cleanRel, err := ValidateRelativePath(relDir)
	if err != nil {
		return nil, fmt.Errorf("invalid subdirectory %q: %w", relDir, err)
	}
	if mkErr := root.MkdirAll(cleanRel, DirPerm); mkErr != nil {
		return nil, fmt.Errorf("create subdirectory %q: %w", cleanRel, mkErr)
	}
	sub, err := root.OpenRoot(cleanRel)
	if err != nil {
		return nil, fmt.Errorf("open subdirectory root %q: %w", cleanRel, err)
	}
	return sub, nil
}

// ValidateRelativePath verifies raw is a clean, slash-separated relative path
// with no traversal segments, NUL bytes, backslashes, or drive prefixes.
func ValidateRelativePath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
	}
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: %q", ErrUnsafePath, raw)
		}
	}
	return raw, nil
}

// ValidateSingleComponent verifies name is a safe single path element without slashes.
func ValidateSingleComponent(name string) error {
	if _, err := ValidateRelativePath(name); err != nil {
		return err
	}
	if strings.ContainsRune(name, '/') {
		return fmt.Errorf("%w: multi-component entry %q", ErrUnsafePath, name)
	}
	return nil
}

// ValidateExtension verifies ext is a safe leading-dot file extension (for example ".json").
func ValidateExtension(ext string) error {
	if ext == "" || ext == "." || !strings.HasPrefix(ext, ".") {
		return fmt.Errorf("%w: extension %q must start with a dot", ErrUnsafePath, ext)
	}
	if strings.ContainsAny(ext, `/\`+"\x00") || strings.Contains(ext, "..") {
		return fmt.Errorf("%w: extension %q contains unsafe characters", ErrUnsafePath, ext)
	}
	return nil
}

// Pending represents an uncommitted temporary file inside an os.Root.
// Callers should defer Abort() and call Commit() once all writes and checks succeed.
type Pending struct {
	root      *os.Root
	targetRel string
	tempRel   string
	file      *os.File
	closed    bool
	committed bool
	aborted   bool
}

// Create prepares a unique temporary file in root adjacent to relPath.
// Parent directories are created as needed. Fails with ErrTargetIsDirectory if
// relPath already exists as a directory.
func Create(root *os.Root, relPath string) (*Pending, error) {
	cleanRel, err := ValidateRelativePath(relPath)
	if err != nil {
		return nil, err
	}

	dir := path.Dir(cleanRel)
	if dir != "." {
		if mkErr := root.MkdirAll(dir, DirPerm); mkErr != nil {
			return nil, fmt.Errorf("create directory %q: %w", dir, mkErr)
		}
	}

	if info, statErr := root.Stat(cleanRel); statErr == nil && info.IsDir() {
		return nil, fmt.Errorf("%w: %q", ErrTargetIsDirectory, cleanRel)
	}

	tempRel, f, err := createTempInRoot(root, dir)
	if err != nil {
		return nil, err
	}

	return &Pending{
		root:      root,
		targetRel: cleanRel,
		tempRel:   tempRel,
		file:      f,
	}, nil
}

// File returns the underlying writable file handle.
func (p *Pending) File() *os.File {
	return p.file
}

// TempRelPath returns the relative path of the staging temporary file within its root.
func (p *Pending) TempRelPath() string {
	return p.tempRel
}

// TargetRelPath returns the validated relative destination path within its root.
func (p *Pending) TargetRelPath() string {
	return p.targetRel
}

// Close closes the temporary file handle so callers may reopen and verify the
// staged contents before calling Commit. Calling Close more than once is a no-op.
func (p *Pending) Close() error {
	if p.closed || p.file == nil {
		return nil
	}
	p.closed = true
	if err := p.file.Close(); err != nil {
		return fmt.Errorf("close temporary file for %q: %w", p.targetRel, err)
	}
	return nil
}

// Commit closes the temporary file (if still open) and atomically renames it to TargetRelPath.
func (p *Pending) Commit() error {
	if p.aborted {
		return fmt.Errorf("cannot commit aborted write for %q", p.targetRel)
	}
	if p.committed {
		return nil
	}
	if err := p.Close(); err != nil {
		return err
	}
	if err := p.root.Rename(p.tempRel, p.targetRel); err != nil {
		return fmt.Errorf("commit %q: %w", p.targetRel, err)
	}
	p.committed = true
	return nil
}

// Abort closes the temporary file (if still open) and removes it from disk.
// Abort is idempotent and is a no-op after Commit succeeds.
func (p *Pending) Abort() error {
	if p.committed || p.aborted {
		return nil
	}
	p.aborted = true

	var closeErr error
	if !p.closed && p.file != nil {
		p.closed = true
		closeErr = p.file.Close()
	}

	removeErr := p.root.Remove(p.tempRel)
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}

	if err := errors.Join(closeErr, removeErr); err != nil {
		return fmt.Errorf("abort temporary file %q: %w", p.tempRel, err)
	}
	return nil
}

// WriteReader atomically streams r into relPath inside root.
// On any error, the destination file is left untouched and no temporary file remains.
func WriteReader(root *os.Root, relPath string, r io.Reader) (int64, error) {
	p, err := Create(root, relPath)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = p.Abort()
	}()

	written, copyErr := io.Copy(p.File(), r)
	if copyErr != nil {
		return written, fmt.Errorf("write %q: %w", relPath, copyErr)
	}
	if commitErr := p.Commit(); commitErr != nil {
		return written, commitErr
	}
	return written, nil
}

// WriteBytes atomically writes data into relPath inside root.
func WriteBytes(root *os.Root, relPath string, data []byte) error {
	_, err := WriteReader(root, relPath, bytes.NewReader(data))
	return err
}

// WriteFile atomically streams r into targetPath by confining the write to
// targetPath's parent directory via os.Root. Paths ending in a separator or
// resolving to an existing directory fail with ErrTargetIsDirectory.
func WriteFile(targetPath string, r io.Reader) (int64, error) {
	if targetPath == "" {
		return 0, fmt.Errorf("%w: empty target path", ErrUnsafePath)
	}
	if strings.HasSuffix(targetPath, "/") || strings.HasSuffix(targetPath, string(os.PathSeparator)) {
		return 0, fmt.Errorf("%w: %q", ErrTargetIsDirectory, targetPath)
	}
	if info, statErr := os.Stat(targetPath); statErr == nil && info.IsDir() {
		return 0, fmt.Errorf("%w: %q", ErrTargetIsDirectory, targetPath)
	}

	dir := filepath.Dir(targetPath)
	base := filepath.Base(targetPath)
	if err := ValidateSingleComponent(base); err != nil {
		return 0, fmt.Errorf("invalid target file name %q: %w", targetPath, err)
	}

	root, err := OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()

	return WriteReader(root, base, r)
}

// CollisionTracker detects Unicode case-fold equivalent path collisions across planned outputs.
type CollisionTracker struct {
	seen map[string]string
}

// NewCollisionTracker creates a CollisionTracker pre-sized for capacity entries.
func NewCollisionTracker(capacity int) *CollisionTracker {
	return &CollisionTracker{
		seen: make(map[string]string, max(capacity, 0)),
	}
}

// Add records destRel as originating from source, returning ErrDestinationCollision
// if another entry already maps to a Unicode case-fold equivalent path (matching strings.EqualFold).
func (t *CollisionTracker) Add(destRel, source string) error {
	folded := canonicalCaseFold(destRel)
	if prev, dup := t.seen[folded]; dup {
		return fmt.Errorf(
			"destination collision between %q and %q (%q): %w",
			prev, source, destRel, ErrDestinationCollision,
		)
	}
	t.seen[folded] = source
	return nil
}

func canonicalCaseFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(canonicalFoldRune(r))
	}
	return b.String()
}

func canonicalFoldRune(r rune) rune {
	minR := r
	for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
		if cur < minR {
			minR = cur
		}
	}
	return minR
}

func createTempInRoot(root *os.Root, dir string) (string, *os.File, error) {
	var randBuf [tempRandomBytes]byte
	for range tempMaxAttempts {
		if _, err := rand.Read(randBuf[:]); err != nil {
			return "", nil, fmt.Errorf("generate temporary file name: %w", err)
		}
		name := ".atomic-" + hex.EncodeToString(randBuf[:]) + ".tmp"
		rel := name
		if dir != "." {
			rel = path.Join(dir, name)
		}
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, FilePerm)
		if err == nil {
			return rel, f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("create temporary file in %q: %w", dir, err)
		}
	}
	return "", nil, fmt.Errorf("allocate unique temporary file in %q", dir)
}
