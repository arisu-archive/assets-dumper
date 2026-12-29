package rawdata

import (
	"archive/zip"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arisu-archive/assets-dumper/internal/archive"
	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

const (
	dirGroundGrid      = "rawdata/ground/grid"
	dirGroundNodeLayer = "rawdata/ground/nodelayer"
	dirGroundStage     = "rawdata/ground/stage/bytes"
	dirRootMotion      = "rawdata/rootmotion"
	dirPropRootMotion  = "rawdata/proprootmotion"
)

// ExtractConfig configures catalog-driven streaming rawdata extraction.
type ExtractConfig struct {
	Server    resourceapi.Server
	Catalog   []resourceapi.Archive
	InputPath string
	OutputDir string
}

type rawTarget struct {
	destRel   string
	leafLower string
}

type rawLeafSpec struct {
	archive     resourceapi.Archive
	targets     []rawTarget
	byLeafLower map[string]rawTarget
}

type rawEntrySpec struct {
	archive      resourceapi.Archive
	leaf         *rawLeafSpec
	innerByLower map[string]rawLeafSpec
}

type rawCatalogIndex struct {
	rawByLower    map[string]rawEntrySpec
	nonRawByLower map[string]string
}

type matchedRawInput struct {
	filePath string
	spec     rawEntrySpec
}

type includeClassification struct {
	targets   []rawTarget
	hasRaw    bool
	hasNonRaw bool
}

type packExtractor struct {
	server    resourceapi.Server
	spec      rawEntrySpec
	seenInner map[string]struct{}
	outRoot   *os.Root
}

// Extract verifies catalog metadata, streams matching standalone or nested
// TablePatchPack archives, and atomically writes rawdata outputs inside OutputDir.
func Extract(ctx context.Context, cfg ExtractConfig) error {
	if !cfg.Server.IsValid() {
		return fmt.Errorf("%w: %s", resourceapi.ErrInvalidServer, cfg.Server)
	}

	idx, err := buildCatalogIndex(cfg.Catalog)
	if err != nil {
		return err
	}

	matched, err := matchInputs(cfg.InputPath, idx)
	if err != nil {
		return err
	}

	if err = checkDestinationCollisions(matched); err != nil {
		return err
	}

	outRoot, err := atomicfile.OpenRoot(cfg.OutputDir)
	if err != nil {
		return fmt.Errorf("open output root: %w", err)
	}

	var runErr error
	for _, item := range matched {
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = fmt.Errorf("raw extraction canceled: %w", ctxErr)
			break
		}
		if verifyErr := verifyFileIntegrity(cfg.Server, item.filePath, item.spec.archive); verifyErr != nil {
			runErr = verifyErr
			break
		}
		if item.spec.leaf != nil {
			runErr = extractStandaloneZip(ctx, item.filePath, *item.spec.leaf, outRoot)
		} else {
			runErr = extractNestedPack(ctx, cfg.Server, item, outRoot)
		}
		if runErr != nil {
			break
		}
	}

	closeErr := outRoot.Close()
	if runErr != nil {
		return runErr
	}
	if closeErr != nil {
		return fmt.Errorf("close output root: %w", closeErr)
	}
	return nil
}

func isRawFamilyDir(dir string) bool {
	switch dir {
	case dirGroundGrid, dirGroundNodeLayer, dirGroundStage, dirRootMotion, dirPropRootMotion:
		return true
	default:
		return false
	}
}

func isNestedUnderRawFamily(rel string) bool {
	lower := strings.ToLower(rel)
	prefixes := [5]string{
		dirGroundGrid + "/",
		dirGroundNodeLayer + "/",
		dirGroundStage + "/",
		dirRootMotion + "/",
		dirPropRootMotion + "/",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(lower, prefix) {
			rest := lower[len(prefix):]
			if strings.ContainsRune(rest, '/') {
				return true
			}
		}
	}
	return false
}

func classifyIncludes(archiveName string, includes []string) (includeClassification, error) {
	var res includeClassification
	for _, inc := range includes {
		normalized := strings.ReplaceAll(inc, "\\", "/")
		touchesRaw := strings.HasPrefix(strings.ToLower(normalized), "rawdata/")
		cleanRel, pathErr := atomicfile.ValidateRelativePath(inc)
		if pathErr != nil {
			if touchesRaw {
				return includeClassification{}, fmt.Errorf("archive %q include %q: %w", archiveName, inc, pathErr)
			}
			res.hasNonRaw = true
			continue
		}

		dir := path.Dir(cleanRel)
		if isRawFamilyDir(dir) {
			res.hasRaw = true
			res.targets = append(res.targets, rawTarget{
				destRel:   cleanRel,
				leafLower: strings.ToLower(path.Base(cleanRel)),
			})
			continue
		}
		if isNestedUnderRawFamily(cleanRel) {
			return includeClassification{}, fmt.Errorf(
				"archive %q include %q uses nested subdirectory under rawdata family: %w",
				archiveName, inc, atomicfile.ErrUnsafePath,
			)
		}
		res.hasNonRaw = true
	}
	return res, nil
}

func buildLeafSpec(entry resourceapi.Archive) (rawLeafSpec, bool, error) {
	if entry.Size < 0 {
		return rawLeafSpec{}, false, fmt.Errorf(
			"archive %q has negative size %d: %w", entry.Name, entry.Size, ErrCatalogMismatch,
		)
	}
	cls, err := classifyIncludes(entry.Name, entry.Includes)
	if err != nil {
		return rawLeafSpec{}, false, err
	}
	if cls.hasRaw && cls.hasNonRaw {
		return rawLeafSpec{}, false, fmt.Errorf(
			"archive %q mixes rawdata and non-rawdata includes: %w", entry.Name, ErrCatalogMismatch,
		)
	}
	if !cls.hasRaw {
		return rawLeafSpec{}, false, nil
	}
	if nameErr := atomicfile.ValidateSingleComponent(entry.Name); nameErr != nil {
		return rawLeafSpec{}, false, fmt.Errorf("invalid catalog archive name %q: %w", entry.Name, nameErr)
	}

	byLeafLower := make(map[string]rawTarget, len(cls.targets))
	for _, target := range cls.targets {
		if prev, dup := byLeafLower[target.leafLower]; dup {
			return rawLeafSpec{}, false, fmt.Errorf(
				"archive %q has colliding targets %q and %q: %w",
				entry.Name, prev.destRel, target.destRel, atomicfile.ErrDestinationCollision,
			)
		}
		byLeafLower[target.leafLower] = target
	}

	return rawLeafSpec{
		archive:     entry,
		targets:     cls.targets,
		byLeafLower: byLeafLower,
	}, true, nil
}

func buildPackSpec(entry resourceapi.Archive) (rawEntrySpec, bool, error) {
	if entry.Size < 0 {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q has negative size %d: %w", entry.Name, entry.Size, ErrCatalogMismatch,
		)
	}
	if len(entry.Includes) > 0 {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q cannot declare both inner archives and direct includes: %w",
			entry.Name, ErrCatalogMismatch,
		)
	}

	innerByLower := make(map[string]rawLeafSpec, len(entry.Inner))
	hasRaw := false
	hasNonRaw := false
	for _, inner := range entry.Inner {
		if len(inner.Inner) > 0 {
			return rawEntrySpec{}, false, fmt.Errorf(
				"patch pack %q contains doubly nested archive %q: %w",
				entry.Name, inner.Name, ErrCatalogMismatch,
			)
		}
		leaf, isRaw, err := buildLeafSpec(inner)
		if err != nil {
			return rawEntrySpec{}, false, fmt.Errorf("patch pack %q: %w", entry.Name, err)
		}
		if !isRaw {
			hasNonRaw = true
			continue
		}
		hasRaw = true
		lowerInner := strings.ToLower(inner.Name)
		if _, dup := innerByLower[lowerInner]; dup {
			return rawEntrySpec{}, false, fmt.Errorf(
				"patch pack %q has duplicate inner archive %q: %w",
				entry.Name, inner.Name, ErrCatalogMismatch,
			)
		}
		innerByLower[lowerInner] = leaf
	}

	if hasRaw && hasNonRaw {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q mixes rawdata and non-rawdata inner archives: %w",
			entry.Name, ErrCatalogMismatch,
		)
	}
	if !hasRaw {
		return rawEntrySpec{}, false, nil
	}
	if nameErr := atomicfile.ValidateSingleComponent(entry.Name); nameErr != nil {
		return rawEntrySpec{}, false, fmt.Errorf("invalid catalog patch pack name %q: %w", entry.Name, nameErr)
	}

	return rawEntrySpec{
		archive:      entry,
		innerByLower: innerByLower,
	}, true, nil
}

func buildCatalogIndex(archives []resourceapi.Archive) (rawCatalogIndex, error) {
	idx := rawCatalogIndex{
		rawByLower:    make(map[string]rawEntrySpec),
		nonRawByLower: make(map[string]string),
	}

	for _, entry := range archives {
		var (
			spec  rawEntrySpec
			isRaw bool
			err   error
		)
		if len(entry.Inner) > 0 {
			spec, isRaw, err = buildPackSpec(entry)
		} else {
			var leaf rawLeafSpec
			leaf, isRaw, err = buildLeafSpec(entry)
			if isRaw {
				spec = rawEntrySpec{archive: entry, leaf: &leaf}
			}
		}
		if err != nil {
			return rawCatalogIndex{}, err
		}

		lowerName := strings.ToLower(entry.Name)
		if !isRaw {
			idx.nonRawByLower[lowerName] = entry.Name
			continue
		}
		if prev, dup := idx.rawByLower[lowerName]; dup {
			return rawCatalogIndex{}, fmt.Errorf(
				"duplicate rawdata archive name %q (conflicts with %q): %w",
				entry.Name, prev.archive.Name, ErrCatalogMismatch,
			)
		}
		idx.rawByLower[lowerName] = spec
	}

	return idx, nil
}

func matchInputs(inputPath string, idx rawCatalogIndex) ([]matchedRawInput, error) {
	files, isDir, err := collectFiles(inputPath)
	if err != nil {
		return nil, fmt.Errorf("inspect input path: %w", err)
	}
	if !isDir {
		return matchSingleInput(files[0], idx)
	}

	matched := make([]matchedRawInput, 0, len(files))
	seenArchive := make(map[string]string)
	for _, filePath := range files {
		lowerBase := strings.ToLower(filepath.Base(filePath))
		spec, ok := idx.rawByLower[lowerBase]
		if !ok {
			continue
		}
		if prevPath, dup := seenArchive[lowerBase]; dup {
			return nil, fmt.Errorf(
				"ambiguous duplicate files for catalog archive %q (%q and %q): %w",
				spec.archive.Name, prevPath, filePath, ErrCatalogMismatch,
			)
		}
		seenArchive[lowerBase] = filePath
		matched = append(matched, matchedRawInput{
			filePath: filePath,
			spec:     spec,
		})
	}
	if len(matched) == 0 {
		return nil, fmt.Errorf(
			"no rawdata archives matching table catalog found in %q: %w",
			inputPath, ErrCatalogMismatch,
		)
	}
	return matched, nil
}

func matchSingleInput(filePath string, idx rawCatalogIndex) ([]matchedRawInput, error) {
	base := filepath.Base(filePath)
	lowerBase := strings.ToLower(base)
	if spec, ok := idx.rawByLower[lowerBase]; ok {
		return []matchedRawInput{{filePath: filePath, spec: spec}}, nil
	}
	if origName, ok := idx.nonRawByLower[lowerBase]; ok {
		return nil, fmt.Errorf(
			"archive %q is not in the supported rawdata families (extract without --catalog for legacy archives): %w",
			origName, ErrCatalogMismatch,
		)
	}
	return nil, fmt.Errorf("archive %q not found in table catalog: %w", base, ErrCatalogMismatch)
}

func collectFiles(inputPath string) ([]string, bool, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, false, fmt.Errorf("stat %q: %w", inputPath, err)
	}
	if !info.IsDir() {
		return []string{inputPath}, false, nil
	}

	var files []string
	walkErr := filepath.Walk(inputPath, func(p string, fi os.FileInfo, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if !fi.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if walkErr != nil {
		return nil, true, fmt.Errorf("walk directory %q: %w", inputPath, walkErr)
	}
	return files, true, nil
}

func checkDestinationCollisions(matched []matchedRawInput) error {
	tracker := atomicfile.NewCollisionTracker(len(matched))
	recordTargets := func(targets []rawTarget) error {
		for _, target := range targets {
			if err := tracker.Add(target.destRel, target.destRel); err != nil {
				return fmt.Errorf("check raw destination: %w", err)
			}
		}
		return nil
	}

	for _, item := range matched {
		if item.spec.leaf != nil {
			if err := recordTargets(item.spec.leaf.targets); err != nil {
				return err
			}
			continue
		}
		for _, k := range sortedMapKeys(item.spec.innerByLower) {
			if err := recordTargets(item.spec.innerByLower[k].targets); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func verifyArchiveDigest(
	server resourceapi.Server,
	entry resourceapi.Archive,
	actualSize int64,
	actualCRC uint32,
) error {
	enforceSize := server != resourceapi.ServerGlobal || entry.Size > 0
	if enforceSize && actualSize != entry.Size {
		return fmt.Errorf(
			"archive %q size mismatch: got %d, want %d: %w",
			entry.Name, actualSize, entry.Size, archive.ErrZipIntegrity,
		)
	}
	enforceCRC := server != resourceapi.ServerGlobal || entry.CRC32 != 0
	if enforceCRC && actualCRC != entry.CRC32 {
		return fmt.Errorf(
			"archive %q CRC32 mismatch: got %08x, want %08x: %w",
			entry.Name, actualCRC, entry.CRC32, archive.ErrZipIntegrity,
		)
	}
	return nil
}

func verifyFileIntegrity(server resourceapi.Server, filePath string, entry resourceapi.Archive) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open archive %q: %w", filepath.Base(filePath), err)
	}
	defer f.Close()

	hasher := crc32.NewIEEE()
	actualSize, copyErr := io.Copy(hasher, f)
	if copyErr != nil {
		return fmt.Errorf("hash archive %q: %w", entry.Name, copyErr)
	}
	return verifyArchiveDigest(server, entry, actualSize, hasher.Sum32())
}

func extractStandaloneZip(ctx context.Context, filePath string, spec rawLeafSpec, outRoot *os.Root) error {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return fmt.Errorf("open zip %q: %w: %w", spec.archive.Name, archive.ErrZipIntegrity, err)
	}
	extractErr := extractLeafZip(ctx, &zr.Reader, spec, outRoot)
	closeErr := zr.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("close zip %q: %w", spec.archive.Name, closeErr)
	}
	return nil
}

func extractNestedPack(
	ctx context.Context,
	server resourceapi.Server,
	item matchedRawInput,
	outRoot *os.Root,
) error {
	spec := item.spec
	outerZR, err := zip.OpenReader(item.filePath)
	if err != nil {
		return fmt.Errorf("open patch pack %q: %w: %w", spec.archive.Name, archive.ErrZipIntegrity, err)
	}
	defer outerZR.Close()

	pack := &packExtractor{
		server:    server,
		spec:      spec,
		seenInner: make(map[string]struct{}, len(spec.innerByLower)),
		outRoot:   outRoot,
	}
	for _, outerEntry := range outerZR.File {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("raw extraction canceled: %w", ctxErr)
		}
		if err = pack.extractInner(ctx, outerEntry); err != nil {
			return err
		}
	}

	if len(pack.seenInner) != len(spec.innerByLower) {
		for _, k := range sortedMapKeys(spec.innerByLower) {
			if _, ok := pack.seenInner[k]; !ok {
				return fmt.Errorf(
					"patch pack %q missing inner archive %q declared in table catalog: %w",
					spec.archive.Name, spec.innerByLower[k].archive.Name, ErrCatalogMismatch,
				)
			}
		}
	}
	return nil
}

func (p *packExtractor) extractInner(ctx context.Context, outerEntry *zip.File) error {
	if outerEntry.FileInfo().IsDir() {
		return fmt.Errorf(
			"patch pack %q contains unexpected directory entry %q: %w",
			p.spec.archive.Name, outerEntry.Name, atomicfile.ErrUnsafePath,
		)
	}
	if err := atomicfile.ValidateSingleComponent(outerEntry.Name); err != nil {
		return fmt.Errorf("patch pack %q: %w", p.spec.archive.Name, err)
	}

	lowerName := strings.ToLower(outerEntry.Name)
	innerSpec, ok := p.spec.innerByLower[lowerName]
	if !ok {
		return fmt.Errorf(
			"patch pack %q contains unexpected inner archive %q not in table catalog: %w",
			p.spec.archive.Name, outerEntry.Name, ErrCatalogMismatch,
		)
	}
	if _, dup := p.seenInner[lowerName]; dup {
		return fmt.Errorf(
			"patch pack %q contains duplicate inner archive %q: %w",
			p.spec.archive.Name, outerEntry.Name, ErrCatalogMismatch,
		)
	}
	p.seenInner[lowerName] = struct{}{}

	return p.spoolAndExtractInnerZip(ctx, outerEntry, innerSpec)
}

func (p *packExtractor) spoolAndExtractInnerZip(
	ctx context.Context,
	outerEntry *zip.File,
	innerSpec rawLeafSpec,
) error {
	rc, err := archive.OpenVerifiedEntry(outerEntry, nil, false)
	if err != nil {
		return fmt.Errorf("open inner archive %q: %w", innerSpec.archive.Name, err)
	}

	tmpFile, err := os.CreateTemp("", "assets-dumper-raw-inner-*.zip")
	if err != nil {
		_ = rc.Close()
		return fmt.Errorf("create spool file for %q: %w", innerSpec.archive.Name, err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	hasher := crc32.NewIEEE()
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), rc)
	closeRCErr := rc.Close()
	if copyErr != nil {
		return fmt.Errorf("stream inner archive %q: %w", innerSpec.archive.Name, copyErr)
	}
	if closeRCErr != nil {
		return fmt.Errorf("close outer stream for %q: %w", innerSpec.archive.Name, closeRCErr)
	}

	if digestErr := verifyArchiveDigest(p.server, innerSpec.archive, written, hasher.Sum32()); digestErr != nil {
		return fmt.Errorf("inner %w", digestErr)
	}

	innerZR, zipErr := zip.NewReader(tmpFile, written)
	if zipErr != nil {
		return fmt.Errorf("open inner zip %q: %w: %w", innerSpec.archive.Name, archive.ErrZipIntegrity, zipErr)
	}

	return extractLeafZip(ctx, innerZR, innerSpec, p.outRoot)
}

func extractLeafZip(ctx context.Context, zr *zip.Reader, spec rawLeafSpec, outRoot *os.Root) error {
	// Derive password from the exact-case catalog Archive.Name, never from a lowercased entry name.
	password := fbsutils.CreateZipPassword(spec.archive.Name)
	seen := make(map[string]struct{}, len(spec.byLeafLower))

	for _, entry := range zr.File {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("raw extraction canceled: %w", ctxErr)
		}
		if entry.FileInfo().IsDir() {
			return fmt.Errorf(
				"archive %q contains unexpected directory entry %q: %w",
				spec.archive.Name, entry.Name, atomicfile.ErrUnsafePath,
			)
		}
		if pathErr := atomicfile.ValidateSingleComponent(entry.Name); pathErr != nil {
			return fmt.Errorf("archive %q: %w", spec.archive.Name, pathErr)
		}

		leafLower := strings.ToLower(entry.Name)
		target, ok := spec.byLeafLower[leafLower]
		if !ok {
			return fmt.Errorf(
				"archive %q contains unexpected entry %q not in table catalog: %w",
				spec.archive.Name, entry.Name, ErrCatalogMismatch,
			)
		}
		if _, dup := seen[leafLower]; dup {
			return fmt.Errorf(
				"archive %q contains duplicate entry %q: %w",
				spec.archive.Name, entry.Name, ErrCatalogMismatch,
			)
		}
		seen[leafLower] = struct{}{}

		if err := extractSingleEntry(entry, password, target.destRel, outRoot); err != nil {
			return fmt.Errorf("archive %q: %w", spec.archive.Name, err)
		}
	}

	if len(seen) != len(spec.byLeafLower) {
		for _, k := range sortedMapKeys(spec.byLeafLower) {
			if _, ok := seen[k]; !ok {
				return fmt.Errorf(
					"archive %q missing entry %q declared in table catalog: %w",
					spec.archive.Name, spec.byLeafLower[k].destRel, ErrCatalogMismatch,
				)
			}
		}
	}
	return nil
}

func extractSingleEntry(entry *zip.File, password []byte, destRel string, outRoot *os.Root) error {
	vr, err := archive.OpenVerifiedEntry(entry, password, false)
	if err != nil {
		return fmt.Errorf("open entry %q: %w", entry.Name, err)
	}
	_, writeErr := atomicfile.WriteReader(outRoot, destRel, vr)
	closeErr := vr.Close()
	if writeErr != nil {
		return fmt.Errorf("write entry %q: %w", entry.Name, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close entry %q: %w", entry.Name, closeErr)
	}
	return nil
}
