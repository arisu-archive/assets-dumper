package extractor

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

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	rawDirGroundGrid      = "rawdata/ground/grid"
	rawDirGroundNodeLayer = "rawdata/ground/nodelayer"
	rawDirGroundStage     = "rawdata/ground/stage/bytes"
	rawDirRootMotion      = "rawdata/rootmotion"
	rawDirPropRootMotion  = "rawdata/proprootmotion"
)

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

type rawIncludeClassification struct {
	targets   []rawTarget
	hasRaw    bool
	hasNonRaw bool
}

func cloneArchives(archives []resourceapi.Archive) []resourceapi.Archive {
	if archives == nil {
		return nil
	}
	out := make([]resourceapi.Archive, len(archives))
	for i, a := range archives {
		out[i] = resourceapi.Archive{
			Name:     a.Name,
			Size:     a.Size,
			CRC32:    a.CRC32,
			Includes: slices.Clone(a.Includes),
			Inner:    cloneArchives(a.Inner),
		}
	}
	return out
}

func isRawFamilyDir(dir string) bool {
	switch dir {
	case rawDirGroundGrid, rawDirGroundNodeLayer, rawDirGroundStage, rawDirRootMotion, rawDirPropRootMotion:
		return true
	default:
		return false
	}
}

func isNestedUnderRawFamily(rel string) bool {
	lower := strings.ToLower(rel)
	prefixes := [5]string{
		rawDirGroundGrid + "/",
		rawDirGroundNodeLayer + "/",
		rawDirGroundStage + "/",
		rawDirRootMotion + "/",
		rawDirPropRootMotion + "/",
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

func validateSafeSingleComponent(name string) error {
	if _, err := validateSafeRelativePath(name); err != nil {
		return err
	}
	if strings.ContainsRune(name, '/') {
		return fmt.Errorf("%w: multi-component entry %q", ErrUnsafePath, name)
	}
	return nil
}

func classifyRawIncludes(archiveName string, includes []string) (rawIncludeClassification, error) {
	var res rawIncludeClassification
	for _, inc := range includes {
		normalized := strings.ReplaceAll(inc, "\\", "/")
		touchesRaw := strings.HasPrefix(strings.ToLower(normalized), "rawdata/")
		cleanRel, pathErr := validateSafeRelativePath(inc)
		if pathErr != nil {
			if touchesRaw {
				return rawIncludeClassification{}, fmt.Errorf("archive %q include %q: %w", archiveName, inc, pathErr)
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
			return rawIncludeClassification{}, fmt.Errorf(
				"archive %q include %q uses nested subdirectory under rawdata family: %w",
				archiveName, inc, ErrUnsafePath,
			)
		}
		res.hasNonRaw = true
	}
	return res, nil
}

func buildRawLeafSpec(archive resourceapi.Archive) (rawLeafSpec, bool, error) {
	if archive.Size < 0 {
		return rawLeafSpec{}, false, fmt.Errorf(
			"archive %q has negative size %d: %w", archive.Name, archive.Size, ErrCatalogMismatch,
		)
	}
	cls, err := classifyRawIncludes(archive.Name, archive.Includes)
	if err != nil {
		return rawLeafSpec{}, false, err
	}
	if cls.hasRaw && cls.hasNonRaw {
		return rawLeafSpec{}, false, fmt.Errorf(
			"archive %q mixes rawdata and non-rawdata includes: %w", archive.Name, ErrCatalogMismatch,
		)
	}
	if !cls.hasRaw {
		return rawLeafSpec{}, false, nil
	}
	if nameErr := validateSafeSingleComponent(archive.Name); nameErr != nil {
		return rawLeafSpec{}, false, fmt.Errorf("invalid catalog archive name %q: %w", archive.Name, nameErr)
	}

	byLeafLower := make(map[string]rawTarget, len(cls.targets))
	for _, target := range cls.targets {
		if prev, dup := byLeafLower[target.leafLower]; dup {
			return rawLeafSpec{}, false, fmt.Errorf(
				"archive %q has colliding targets %q and %q: %w",
				archive.Name, prev.destRel, target.destRel, ErrDestinationCollision,
			)
		}
		byLeafLower[target.leafLower] = target
	}

	return rawLeafSpec{
		archive:     archive,
		targets:     cls.targets,
		byLeafLower: byLeafLower,
	}, true, nil
}

func buildRawPackSpec(archive resourceapi.Archive) (rawEntrySpec, bool, error) {
	if archive.Size < 0 {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q has negative size %d: %w", archive.Name, archive.Size, ErrCatalogMismatch,
		)
	}
	if len(archive.Includes) > 0 {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q cannot declare both inner archives and direct includes: %w",
			archive.Name, ErrCatalogMismatch,
		)
	}

	innerByLower := make(map[string]rawLeafSpec, len(archive.Inner))
	hasRaw := false
	hasNonRaw := false
	for _, inner := range archive.Inner {
		if len(inner.Inner) > 0 {
			return rawEntrySpec{}, false, fmt.Errorf(
				"patch pack %q contains doubly nested archive %q: %w",
				archive.Name, inner.Name, ErrCatalogMismatch,
			)
		}
		leaf, isRaw, err := buildRawLeafSpec(inner)
		if err != nil {
			return rawEntrySpec{}, false, fmt.Errorf("patch pack %q: %w", archive.Name, err)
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
				archive.Name, inner.Name, ErrCatalogMismatch,
			)
		}
		innerByLower[lowerInner] = leaf
	}

	if hasRaw && hasNonRaw {
		return rawEntrySpec{}, false, fmt.Errorf(
			"patch pack %q mixes rawdata and non-rawdata inner archives: %w",
			archive.Name, ErrCatalogMismatch,
		)
	}
	if !hasRaw {
		return rawEntrySpec{}, false, nil
	}
	if nameErr := validateSafeSingleComponent(archive.Name); nameErr != nil {
		return rawEntrySpec{}, false, fmt.Errorf("invalid catalog patch pack name %q: %w", archive.Name, nameErr)
	}

	return rawEntrySpec{
		archive:      archive,
		innerByLower: innerByLower,
	}, true, nil
}

func buildRawCatalogIndex(archives []resourceapi.Archive) (rawCatalogIndex, error) {
	idx := rawCatalogIndex{
		rawByLower:    make(map[string]rawEntrySpec),
		nonRawByLower: make(map[string]string),
	}

	for _, archive := range archives {
		var (
			spec  rawEntrySpec
			isRaw bool
			err   error
		)
		if len(archive.Inner) > 0 {
			spec, isRaw, err = buildRawPackSpec(archive)
		} else {
			var leaf rawLeafSpec
			leaf, isRaw, err = buildRawLeafSpec(archive)
			if isRaw {
				spec = rawEntrySpec{archive: archive, leaf: &leaf}
			}
		}
		if err != nil {
			return rawCatalogIndex{}, err
		}

		lowerName := strings.ToLower(archive.Name)
		if !isRaw {
			idx.nonRawByLower[lowerName] = archive.Name
			continue
		}
		if prev, dup := idx.rawByLower[lowerName]; dup {
			return rawCatalogIndex{}, fmt.Errorf(
				"duplicate rawdata archive name %q (conflicts with %q): %w",
				archive.Name, prev.archive.Name, ErrCatalogMismatch,
			)
		}
		idx.rawByLower[lowerName] = spec
	}

	return idx, nil
}

func matchRawInputs(inputPath string, idx rawCatalogIndex) ([]matchedRawInput, error) {
	files, isDir, err := getFiles(inputPath)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect input path: %w", err)
	}
	if !isDir {
		return matchSingleRawInput(files[0], idx)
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

func matchSingleRawInput(filePath string, idx rawCatalogIndex) ([]matchedRawInput, error) {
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

func checkDestinationCollisions(matched []matchedRawInput) error {
	seen := make(map[string]string)
	recordTargets := func(targets []rawTarget) error {
		for _, target := range targets {
			lowerDest := strings.ToLower(target.destRel)
			if prev, dup := seen[lowerDest]; dup {
				return fmt.Errorf(
					"destination path collision between %q and %q: %w",
					prev, target.destRel, ErrDestinationCollision,
				)
			}
			seen[lowerDest] = target.destRel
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
		innerKeys := sortedMapKeys(item.spec.innerByLower)
		for _, k := range innerKeys {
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
	archive resourceapi.Archive,
	actualSize int64,
	actualCRC uint32,
) error {
	enforceSize := server != resourceapi.ServerGlobal || archive.Size > 0
	if enforceSize && actualSize != archive.Size {
		return fmt.Errorf(
			"archive %q size mismatch: got %d, want %d: %w",
			archive.Name, actualSize, archive.Size, ErrZipIntegrity,
		)
	}
	enforceCRC := server != resourceapi.ServerGlobal || archive.CRC32 != 0
	if enforceCRC && actualCRC != archive.CRC32 {
		return fmt.Errorf(
			"archive %q CRC32 mismatch: got %08x, want %08x: %w",
			archive.Name, actualCRC, archive.CRC32, ErrZipIntegrity,
		)
	}
	return nil
}

func verifyFileIntegrity(server resourceapi.Server, filePath string, archive resourceapi.Archive) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open archive %q: %w", filepath.Base(filePath), err)
	}
	defer f.Close()

	hasher := crc32.NewIEEE()
	actualSize, copyErr := io.Copy(hasher, f)
	if copyErr != nil {
		return fmt.Errorf("failed to hash archive %q: %w", archive.Name, copyErr)
	}
	return verifyArchiveDigest(server, archive, actualSize, hasher.Sum32())
}

func (c *client) extractRawWithCatalog(ctx context.Context, inputPath, outputPath string) error {
	idx, err := buildRawCatalogIndex(c.catalog)
	if err != nil {
		return err
	}

	matched, err := matchRawInputs(inputPath, idx)
	if err != nil {
		return err
	}

	if err = checkDestinationCollisions(matched); err != nil {
		return err
	}

	if err = os.MkdirAll(outputPath, dirPerm); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	outRoot, err := os.OpenRoot(outputPath)
	if err != nil {
		return fmt.Errorf("failed to open output root: %w", err)
	}

	var runErr error
	for _, item := range matched {
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = fmt.Errorf("raw extraction canceled: %w", ctxErr)
			break
		}
		if verifyErr := verifyFileIntegrity(c.server, item.filePath, item.spec.archive); verifyErr != nil {
			runErr = verifyErr
			break
		}
		if item.spec.leaf != nil {
			runErr = extractStandaloneRawZip(ctx, item.filePath, *item.spec.leaf, outRoot)
		} else {
			runErr = extractNestedRawPack(ctx, c.server, item, outRoot)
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
		return fmt.Errorf("failed to close output root: %w", closeErr)
	}
	return nil
}

func extractStandaloneRawZip(ctx context.Context, filePath string, spec rawLeafSpec, outRoot *os.Root) error {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return fmt.Errorf("failed to open zip %q: %w: %w", spec.archive.Name, ErrZipIntegrity, err)
	}
	extractErr := extractRawLeafZip(ctx, &zr.Reader, spec, outRoot)
	closeErr := zr.Close()
	if extractErr != nil {
		return extractErr
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close zip %q: %w", spec.archive.Name, closeErr)
	}
	return nil
}

type rawPackExtractor struct {
	server    resourceapi.Server
	spec      rawEntrySpec
	seenInner map[string]struct{}
	outRoot   *os.Root
}

func extractNestedRawPack(
	ctx context.Context,
	server resourceapi.Server,
	item matchedRawInput,
	outRoot *os.Root,
) error {
	spec := item.spec
	outerZR, err := zip.OpenReader(item.filePath)
	if err != nil {
		return fmt.Errorf("failed to open patch pack %q: %w: %w", spec.archive.Name, ErrZipIntegrity, err)
	}
	defer outerZR.Close()

	pack := &rawPackExtractor{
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

func (p *rawPackExtractor) extractInner(ctx context.Context, outerEntry *zip.File) error {
	if outerEntry.FileInfo().IsDir() {
		return fmt.Errorf(
			"patch pack %q contains unexpected directory entry %q: %w",
			p.spec.archive.Name, outerEntry.Name, ErrUnsafePath,
		)
	}
	if err := validateSafeSingleComponent(outerEntry.Name); err != nil {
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

func (p *rawPackExtractor) spoolAndExtractInnerZip(
	ctx context.Context,
	outerEntry *zip.File,
	innerSpec rawLeafSpec,
) error {
	rc, err := openVerifiedZipEntry(outerEntry, nil, false)
	if err != nil {
		return fmt.Errorf("failed to open inner archive %q: %w", innerSpec.archive.Name, err)
	}

	tmpFile, err := os.CreateTemp("", "assets-dumper-raw-inner-*.zip")
	if err != nil {
		_ = rc.Close()
		return fmt.Errorf("failed to create spool file for %q: %w", innerSpec.archive.Name, err)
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
		return fmt.Errorf("failed to stream inner archive %q: %w", innerSpec.archive.Name, copyErr)
	}
	if closeRCErr != nil {
		return fmt.Errorf("failed to close outer stream for %q: %w", innerSpec.archive.Name, closeRCErr)
	}

	if digestErr := verifyArchiveDigest(p.server, innerSpec.archive, written, hasher.Sum32()); digestErr != nil {
		return fmt.Errorf("inner %w", digestErr)
	}

	innerZR, zipErr := zip.NewReader(tmpFile, written)
	if zipErr != nil {
		return fmt.Errorf("failed to open inner zip %q: %w: %w", innerSpec.archive.Name, ErrZipIntegrity, zipErr)
	}

	return extractRawLeafZip(ctx, innerZR, innerSpec, p.outRoot)
}

func extractRawLeafZip(ctx context.Context, zr *zip.Reader, spec rawLeafSpec, outRoot *os.Root) error {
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
				spec.archive.Name, entry.Name, ErrUnsafePath,
			)
		}
		if pathErr := validateSafeSingleComponent(entry.Name); pathErr != nil {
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

		if err := extractSingleRawEntry(entry, password, target.destRel, outRoot); err != nil {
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

func extractSingleRawEntry(entry *zip.File, password []byte, destRel string, outRoot *os.Root) error {
	vr, err := openVerifiedZipEntry(entry, password, false)
	if err != nil {
		return err
	}
	writeErr := writeAtomicallyInRoot(outRoot, destRel, vr)
	closeErr := vr.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close entry %q: %w", entry.Name, closeErr)
	}
	return nil
}
