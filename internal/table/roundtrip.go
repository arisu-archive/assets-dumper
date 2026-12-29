package table

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

const (
	float64RelTol = 1e-12
)

type wireComparePair struct {
	wireOrig  reflect.Value
	wireReenc reflect.Value
	decOrig   reflect.Value
	decReenc  reflect.Value
}

type fbPair struct {
	origBuf  []byte
	reencBuf []byte
	table    string
}

type fbPosPair struct {
	origPos  int
	reencPos int
}

type slotSpec struct {
	tablePos  fbPosPair
	slotOff   fbPosPair
	fieldType reflect.Type
	fieldPath string
}

type wireField struct {
	table string
	path  string
}

// VerifyFlatDataRoundTrip verifies that an unmodified encrypted FlatData .bytes
// payload can be decoded and re-encoded without losing vtable fields or distorting
// raw wire values (such as negative float asymmetry or raw string corruption).
func VerifyFlatDataRoundTrip(server resourceapi.Server, name string, encryptedOriginal []byte) error {
	schema, err := LookupFlatData(server, name)
	if err != nil {
		return err
	}
	origWire := DecryptFlatDataBytes(schema, encryptedOriginal)
	return VerifyWireRoundTrip(func() fbsutils.FlatData {
		inst, _ := LookupFlatData(server, name)
		return inst
	}, name, origWire)
}

// VerifyExcelRowRoundTrip verifies that an unmodified ExcelDB FlatBuffers row
// blob can be decoded and re-encoded without losing vtable fields or wire values.
func VerifyExcelRowRoundTrip(server resourceapi.Server, excelName string, origWire []byte) error {
	if _, err := LookupExcel(server, excelName); err != nil {
		return err
	}
	return VerifyWireRoundTrip(func() fbsutils.FlatData {
		inst, _ := LookupExcel(server, excelName)
		return inst
	}, excelName, origWire)
}

// VerifyWireRoundTrip checks that origWire round-trips cleanly through newInstance:
//  1. Normal Unmarshal -> Marshal succeeds.
//  2. Every FlatBuffers table vtable in origWire has no populated slots beyond the
//     Go DTO schema's known fields, and all raw wire strings match identically.
//  3. Keyless (InitKey([]byte{})) unmarshaling of origWire and re-encoded wire
//     yields matching wire-level values for every field.
func VerifyWireRoundTrip(newInstance func() fbsutils.FlatData, tableName string, origWire []byte) error {
	decoded := newInstance()
	if decoded == nil {
		return fmt.Errorf("%w: %s", ErrSchemaNotFound, tableName)
	}
	if err := UnmarshalSafe(decoded, origWire); err != nil {
		return err
	}
	reencWire, err := MarshalSafe(decoded)
	if err != nil {
		return err
	}

	dtoType := derefStructType(reflect.TypeOf(decoded))
	if dtoType != nil {
		pair := fbPair{origBuf: origWire, reencBuf: reencWire, table: tableName}
		if structErr := pair.verifyStructure(dtoType); structErr != nil {
			return structErr
		}
	}

	wireOrig := newInstance()
	wireOrig.InitKey([]byte{})
	if err = UnmarshalSafe(wireOrig, origWire); err != nil {
		return fmt.Errorf("keyless unmarshal original %q: %w", tableName, err)
	}

	wireReenc := newInstance()
	wireReenc.InitKey([]byte{})
	if err = UnmarshalSafe(wireReenc, reencWire); err != nil {
		return fmt.Errorf("keyless unmarshal re-encoded %q: %w", tableName, err)
	}

	reDecoded := newInstance()
	if err = UnmarshalSafe(reDecoded, reencWire); err != nil {
		return fmt.Errorf("unmarshal re-encoded %q: %w", tableName, err)
	}

	return compareWireValue(wireField{table: tableName}, wireComparePair{
		wireOrig:  reflect.ValueOf(wireOrig),
		wireReenc: reflect.ValueOf(wireReenc),
		decOrig:   reflect.ValueOf(decoded),
		decReenc:  reflect.ValueOf(reDecoded),
	})
}

func (p fbPair) verifyStructure(rootType reflect.Type) error {
	origRoot, err := readRootTablePos(p.origBuf)
	if err != nil {
		return &RoundTripError{Table: p.table, Reason: fmt.Sprintf("invalid original flatbuffer: %v", err)}
	}
	reencRoot, err := readRootTablePos(p.reencBuf)
	if err != nil {
		return &RoundTripError{Table: p.table, Reason: fmt.Sprintf("invalid re-encoded flatbuffer: %v", err)}
	}
	return p.verifyTableNode(fbPosPair{origPos: origRoot, reencPos: reencRoot}, rootType, "")
}

func (p fbPair) verifyTableNode(pos fbPosPair, typ reflect.Type, fieldPath string) error {
	fields := dtoSchemaFields(typ)
	origVTable, err := readVTable(p.origBuf, pos.origPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  fieldPath,
			Reason: fmt.Sprintf("read original vtable: %v", err),
		}
	}
	reencVTable, err := readVTable(p.reencBuf, pos.reencPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  fieldPath,
			Reason: fmt.Sprintf("read re-encoded vtable: %v", err),
		}
	}

	if slotErr := checkUnknownVTableSlots(p.table, fieldPath, origVTable, len(fields)); slotErr != nil {
		return slotErr
	}

	for slot, f := range fields {
		spec := slotSpec{
			tablePos:  pos,
			slotOff:   fbPosPair{origPos: slotOffset(origVTable, slot), reencPos: slotOffset(reencVTable, slot)},
			fieldType: f.Type,
			fieldPath: joinFieldPath(fieldPath, jsonFieldName(f)),
		}
		if err = p.verifySlotField(spec); err != nil {
			return err
		}
	}
	return nil
}

func checkUnknownVTableSlots(tableName, fieldPath string, vtable []uint16, knownFields int) error {
	for slot := knownFields; slot < len(vtable); slot++ {
		if vtable[slot] != 0 {
			return &RoundTripError{
				Table: tableName,
				Field: fmt.Sprintf("%s[slot %d]", fieldPath, slot),
				Reason: fmt.Sprintf(
					"binary contains populated vtable slot %d beyond schema field count %d",
					slot, knownFields,
				),
			}
		}
	}
	return nil
}

func (p fbPair) verifySlotField(spec slotSpec) error {
	ft := spec.fieldType
	if ft.Kind() == reflect.String {
		return p.verifyStringSlot(spec)
	}
	if ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.String {
		return p.verifyStringVectorSlot(spec)
	}
	if ft.Kind() == reflect.Slice && isFlatDataStructType(ft.Elem()) {
		return p.verifyTableVectorSlot(spec, derefStructType(ft.Elem()))
	}
	if isFlatDataStructType(ft) {
		return p.verifyNestedTableSlot(spec, derefStructType(ft))
	}
	return nil
}

func (p fbPair) verifyStringSlot(spec slotSpec) error {
	origBytes, err := readSlotString(p.origBuf, spec.tablePos.origPos, spec.slotOff.origPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read original string: %v", err),
		}
	}
	reencBytes, err := readSlotString(p.reencBuf, spec.tablePos.reencPos, spec.slotOff.reencPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read re-encoded string: %v", err),
		}
	}
	if !bytes.Equal(origBytes, reencBytes) {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("raw wire string drifted from %q to %q", origBytes, reencBytes),
		}
	}
	return nil
}

func (p fbPair) verifyStringVectorSlot(spec slotSpec) error {
	origElems, err := readSlotStringVector(p.origBuf, spec.tablePos.origPos, spec.slotOff.origPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read original string vector: %v", err),
		}
	}
	reencElems, err := readSlotStringVector(p.reencBuf, spec.tablePos.reencPos, spec.slotOff.reencPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read re-encoded string vector: %v", err),
		}
	}
	if len(origElems) != len(reencElems) {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("string vector length drifted from %d to %d", len(origElems), len(reencElems)),
		}
	}
	for i := range origElems {
		if !bytes.Equal(origElems[i], reencElems[i]) {
			return &RoundTripError{
				Table:  p.table,
				Field:  fmt.Sprintf("%s[%d]", spec.fieldPath, i),
				Reason: fmt.Sprintf("raw wire string drifted from %q to %q", origElems[i], reencElems[i]),
			}
		}
	}
	return nil
}

func (p fbPair) verifyTableVectorSlot(spec slotSpec, elemType reflect.Type) error {
	origPositions, err := readSlotTableVector(p.origBuf, spec.tablePos.origPos, spec.slotOff.origPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read original table vector: %v", err),
		}
	}
	reencPositions, err := readSlotTableVector(p.reencBuf, spec.tablePos.reencPos, spec.slotOff.reencPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read re-encoded table vector: %v", err),
		}
	}
	if len(origPositions) != len(reencPositions) {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("table vector length drifted from %d to %d", len(origPositions), len(reencPositions)),
		}
	}
	for i := range origPositions {
		elemPath := fmt.Sprintf("%s[%d]", spec.fieldPath, i)
		elemPos := fbPosPair{origPos: origPositions[i], reencPos: reencPositions[i]}
		if err = p.verifyTableNode(elemPos, elemType, elemPath); err != nil {
			return err
		}
	}
	return nil
}

func (p fbPair) verifyNestedTableSlot(spec slotSpec, childType reflect.Type) error {
	if spec.slotOff.origPos == 0 && spec.slotOff.reencPos == 0 {
		return nil
	}
	if spec.slotOff.origPos == 0 || spec.slotOff.reencPos == 0 {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: "nested table presence changed during round-trip",
		}
	}
	origChild, err := readIndirectPos(p.origBuf, spec.tablePos.origPos+spec.slotOff.origPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read original nested table: %v", err),
		}
	}
	reencChild, err := readIndirectPos(p.reencBuf, spec.tablePos.reencPos+spec.slotOff.reencPos)
	if err != nil {
		return &RoundTripError{
			Table:  p.table,
			Field:  spec.fieldPath,
			Reason: fmt.Sprintf("read re-encoded nested table: %v", err),
		}
	}
	return p.verifyTableNode(fbPosPair{origPos: origChild, reencPos: reencChild}, childType, spec.fieldPath)
}

func compareWireValue(wf wireField, pair wireComparePair) error {
	if !pair.wireOrig.IsValid() || !pair.wireReenc.IsValid() {
		if pair.wireOrig.IsValid() != pair.wireReenc.IsValid() {
			return &RoundTripError{Table: wf.table, Field: wf.path, Reason: "value validity changed"}
		}
		return nil
	}
	if pair.wireOrig.Kind() == reflect.Pointer || pair.wireOrig.Kind() == reflect.Interface {
		if pair.wireOrig.IsNil() && pair.wireReenc.IsNil() {
			return nil
		}
		if pair.wireOrig.IsNil() != pair.wireReenc.IsNil() {
			return &RoundTripError{Table: wf.table, Field: wf.path, Reason: "nilness changed during round-trip"}
		}
		return compareWireValue(wf, wireComparePair{
			wireOrig:  pair.wireOrig.Elem(),
			wireReenc: pair.wireReenc.Elem(),
			decOrig:   safeElem(pair.decOrig),
			decReenc:  safeElem(pair.decReenc),
		})
	}

	switch pair.wireOrig.Kind() {
	case reflect.Struct:
		return compareWireStruct(wf, pair)
	case reflect.Slice, reflect.Array:
		return compareWireSlice(wf, pair)
	case reflect.Float32:
		return compareFloat(wf, pair.wireOrig.Float(), pair.wireReenc.Float(), math.Ldexp(1, -22))
	case reflect.Float64:
		return compareFloat(wf, pair.wireOrig.Float(), pair.wireReenc.Float(), float64RelTol)
	default:
		return compareWireScalar(wf, pair)
	}
}

func compareWireScalar(wf wireField, pair wireComparePair) error {
	switch pair.wireOrig.Kind() {
	case reflect.Bool:
		if pair.wireOrig.Bool() != pair.wireReenc.Bool() {
			return wf.driftError(pair.wireOrig.Bool(), pair.wireReenc.Bool())
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return compareWireInt(wf, pair)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return compareWireUint(wf, pair)
	case reflect.String:
		origS, reencS := pair.wireOrig.String(), pair.wireReenc.String()
		if origS != reencS {
			return &RoundTripError{
				Table:  wf.table,
				Field:  wf.path,
				Reason: fmt.Sprintf("wire string drifted from %q to %q", origS, reencS),
			}
		}
	default:
		if !reflect.DeepEqual(pair.wireOrig.Interface(), pair.wireReenc.Interface()) {
			return wf.driftError(pair.wireOrig.Interface(), pair.wireReenc.Interface())
		}
	}
	return nil
}

func compareWireInt(wf wireField, pair wireComparePair) error {
	origI, reencI := pair.wireOrig.Int(), pair.wireReenc.Int()
	if origI == reencI {
		return nil
	}
	// Accept the two stored forms of integer zero (0 XOR tableKey vs omitted 0)
	// only when both original and re-encoded values decode to logical 0.
	if (origI == 0 || reencI == 0) &&
		pair.decOrig.IsValid() && pair.decReenc.IsValid() &&
		pair.decOrig.Int() == 0 && pair.decReenc.Int() == 0 {
		return nil
	}
	return wf.driftError(origI, reencI)
}

func compareWireUint(wf wireField, pair wireComparePair) error {
	origU, reencU := pair.wireOrig.Uint(), pair.wireReenc.Uint()
	if origU == reencU {
		return nil
	}
	if (origU == 0 || reencU == 0) &&
		pair.decOrig.IsValid() && pair.decReenc.IsValid() &&
		pair.decOrig.Uint() == 0 && pair.decReenc.Uint() == 0 {
		return nil
	}
	return wf.driftError(origU, reencU)
}

func (wf wireField) driftError(origV, reencV any) error {
	return &RoundTripError{
		Table:  wf.table,
		Field:  wf.path,
		Reason: fmt.Sprintf("wire value drifted from %v to %v", origV, reencV),
	}
}

func compareWireStruct(wf wireField, pair wireComparePair) error {
	typ := pair.wireOrig.Type()
	fbBaseType := reflect.TypeFor[fbsutils.FlatBuffer]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() || (f.Anonymous && f.Type == fbBaseType) {
			continue
		}
		child := wireField{table: wf.table, path: joinFieldPath(wf.path, jsonFieldName(f))}
		childPair := wireComparePair{
			wireOrig:  pair.wireOrig.Field(i),
			wireReenc: pair.wireReenc.Field(i),
			decOrig:   safeField(pair.decOrig, i),
			decReenc:  safeField(pair.decReenc, i),
		}
		if err := compareWireValue(child, childPair); err != nil {
			return err
		}
	}
	return nil
}

func compareWireSlice(wf wireField, pair wireComparePair) error {
	if pair.wireOrig.Len() != pair.wireReenc.Len() {
		return &RoundTripError{
			Table:  wf.table,
			Field:  wf.path,
			Reason: fmt.Sprintf("slice length drifted from %d to %d", pair.wireOrig.Len(), pair.wireReenc.Len()),
		}
	}
	for i := range pair.wireOrig.Len() {
		child := wireField{table: wf.table, path: fmt.Sprintf("%s[%d]", wf.path, i)}
		childPair := wireComparePair{
			wireOrig:  pair.wireOrig.Index(i),
			wireReenc: pair.wireReenc.Index(i),
			decOrig:   safeIndex(pair.decOrig, i),
			decReenc:  safeIndex(pair.decReenc, i),
		}
		if err := compareWireValue(child, childPair); err != nil {
			return err
		}
	}
	return nil
}

func safeElem(v reflect.Value) reflect.Value {
	if !v.IsValid() || (v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface) || v.IsNil() {
		return reflect.Value{}
	}
	return v.Elem()
}

func safeField(v reflect.Value, idx int) reflect.Value {
	if !v.IsValid() || v.Kind() != reflect.Struct || idx >= v.NumField() {
		return reflect.Value{}
	}
	return v.Field(idx)
}

func safeIndex(v reflect.Value, idx int) reflect.Value {
	if !v.IsValid() || (v.Kind() != reflect.Slice && v.Kind() != reflect.Array) || idx >= v.Len() {
		return reflect.Value{}
	}
	return v.Index(idx)
}

func compareFloat(wf wireField, origF, reencF, relTol float64) error {
	if math.IsNaN(origF) || math.IsNaN(reencF) {
		if math.IsNaN(origF) && math.IsNaN(reencF) {
			return nil
		}
		return &RoundTripError{
			Table:  wf.table,
			Field:  wf.path,
			Reason: fmt.Sprintf("wire float drifted from %v to %v", origF, reencF),
		}
	}
	if origF == reencF {
		return nil
	}
	if math.IsInf(origF, 0) || math.IsInf(reencF, 0) || origF == 0 || reencF == 0 || (origF < 0) != (reencF < 0) {
		return &RoundTripError{
			Table:  wf.table,
			Field:  wf.path,
			Reason: fmt.Sprintf("wire float drifted from %v to %v", origF, reencF),
		}
	}
	scale := math.Max(math.Abs(origF), math.Abs(reencF))
	if math.Abs(origF-reencF)/scale > relTol {
		return &RoundTripError{
			Table:  wf.table,
			Field:  wf.path,
			Reason: fmt.Sprintf("wire float drifted from %v to %v", origF, reencF),
		}
	}
	return nil
}

func readRootTablePos(buf []byte) (int, error) {
	if len(buf) < 4 {
		return 0, fmt.Errorf("buffer too short (%d bytes)", len(buf))
	}
	pos := int(binary.LittleEndian.Uint32(buf[0:4]))
	if pos < 0 || pos+4 > len(buf) {
		return 0, fmt.Errorf("root offset %d out of bounds (%d)", pos, len(buf))
	}
	return pos, nil
}

func readVTable(buf []byte, tablePos int) ([]uint16, error) {
	if tablePos < 0 || tablePos+4 > len(buf) {
		return nil, fmt.Errorf("table offset %d out of bounds (%d)", tablePos, len(buf))
	}
	//nolint:gosec // FlatBuffers SOffsetT is a two's-complement signed 32-bit relative offset.
	rel := int32(binary.LittleEndian.Uint32(buf[tablePos : tablePos+4]))
	vtPos := tablePos - int(rel)
	if vtPos < 0 || vtPos+4 > len(buf) {
		return nil, fmt.Errorf("vtable offset %d out of bounds (%d)", vtPos, len(buf))
	}
	vtSize := int(binary.LittleEndian.Uint16(buf[vtPos : vtPos+2]))
	if vtSize < 4 || vtSize%2 != 0 || vtPos+vtSize > len(buf) {
		return nil, fmt.Errorf("invalid vtable size %d at %d", vtSize, vtPos)
	}
	numSlots := (vtSize - 4) / 2
	slots := make([]uint16, numSlots)
	for i := range numSlots {
		off := vtPos + 4 + i*2
		slots[i] = binary.LittleEndian.Uint16(buf[off : off+2])
	}
	return slots, nil
}

func slotOffset(vtable []uint16, slot int) int {
	if slot < 0 || slot >= len(vtable) {
		return 0
	}
	return int(vtable[slot])
}

func readIndirectPos(buf []byte, fieldPos int) (int, error) {
	if fieldPos < 0 || fieldPos+4 > len(buf) {
		return 0, fmt.Errorf("offset %d out of bounds (%d)", fieldPos, len(buf))
	}
	rel := int(binary.LittleEndian.Uint32(buf[fieldPos : fieldPos+4]))
	target := fieldPos + rel
	if target < 0 || target > len(buf) {
		return 0, fmt.Errorf("indirect target %d out of bounds (%d)", target, len(buf))
	}
	return target, nil
}

func readStringAtOffset(buf []byte, offsetPos int) ([]byte, error) {
	strPos, err := readIndirectPos(buf, offsetPos)
	if err != nil {
		return nil, err
	}
	if strPos+4 > len(buf) {
		return nil, fmt.Errorf("string length at %d out of bounds", strPos)
	}
	strLen := int(binary.LittleEndian.Uint32(buf[strPos : strPos+4]))
	end := strPos + 4 + strLen
	if strLen < 0 || end > len(buf) {
		return nil, fmt.Errorf("string span [%d:%d] out of bounds (%d)", strPos+4, end, len(buf))
	}
	return buf[strPos+4 : end], nil
}

func readSlotString(buf []byte, tablePos, off int) ([]byte, error) {
	if off == 0 {
		return nil, nil
	}
	return readStringAtOffset(buf, tablePos+off)
}

func readSlotStringVector(buf []byte, tablePos, off int) ([][]byte, error) {
	if off == 0 {
		return nil, nil
	}
	vecPos, err := readIndirectPos(buf, tablePos+off)
	if err != nil {
		return nil, err
	}
	if vecPos+4 > len(buf) {
		return nil, fmt.Errorf("vector length at %d out of bounds", vecPos)
	}
	vecLen := int(binary.LittleEndian.Uint32(buf[vecPos : vecPos+4]))
	if vecLen < 0 || vecPos+4+vecLen*4 > len(buf) {
		return nil, fmt.Errorf("string vector length %d out of bounds", vecLen)
	}
	out := make([][]byte, vecLen)
	for i := range vecLen {
		s, strErr := readStringAtOffset(buf, vecPos+4+i*4)
		if strErr != nil {
			return nil, strErr
		}
		out[i] = s
	}
	return out, nil
}

func readSlotTableVector(buf []byte, tablePos, off int) ([]int, error) {
	if off == 0 {
		return nil, nil
	}
	vecPos, err := readIndirectPos(buf, tablePos+off)
	if err != nil {
		return nil, err
	}
	if vecPos+4 > len(buf) {
		return nil, fmt.Errorf("vector length at %d out of bounds", vecPos)
	}
	vecLen := int(binary.LittleEndian.Uint32(buf[vecPos : vecPos+4]))
	if vecLen < 0 || vecPos+4+vecLen*4 > len(buf) {
		return nil, fmt.Errorf("table vector length %d out of bounds", vecLen)
	}
	out := make([]int, vecLen)
	for i := range vecLen {
		elemPos, elemErr := readIndirectPos(buf, vecPos+4+i*4)
		if elemErr != nil {
			return nil, elemErr
		}
		out[i] = elemPos
	}
	return out, nil
}

func derefStructType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func isFlatDataStructType(t reflect.Type) bool {
	st := derefStructType(t)
	if st == nil {
		return false
	}
	return reflect.PointerTo(st).Implements(reflect.TypeFor[fbsutils.FlatData]())
}

func dtoSchemaFields(typ reflect.Type) []reflect.StructField {
	fbBaseType := reflect.TypeFor[fbsutils.FlatBuffer]()
	fields := make([]reflect.StructField, 0, typ.NumField())
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() || (f.Anonymous && f.Type == fbBaseType) {
			continue
		}
		fields = append(fields, f)
	}
	return fields
}

func jsonFieldName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag != "" {
		name, _, _ := strings.Cut(tag, ",")
		if name != "" && name != "-" {
			return name
		}
	}
	return f.Name
}

func joinFieldPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}
