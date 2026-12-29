package table_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	globalexcel "github.com/arisu-archive/arona-flatbuffers/go/excel"
	globalflatdata "github.com/arisu-archive/arona-flatbuffers/go/flatdata"
	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	japanexcel "github.com/arisu-archive/plana-flatbuffers/go/excel"
	japanflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

func TestLookupFlatDataAndExcel(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "constcommonexceltable", table.FlatDataLookupKey("ConstCommonExcelTable.bytes"))
	assert.Equal(t, "AcademyLocationExcel", table.ExcelStructName("Academy_LocationDBSchema"))

	glFD, err := table.LookupFlatData(resourceapi.ServerGlobal, "constcommonexceltable.bytes")
	require.NoError(t, err)
	assert.Equal(t, "ConstCommonExcelTable", glFD.FlatDataName())

	jpFD, err := table.LookupFlatData(resourceapi.ServerJapan, "ConstCommonExcelTable.bytes")
	require.NoError(t, err)
	assert.Equal(t, "ConstCommonExcelTable", jpFD.FlatDataName())

	glEx, err := table.LookupExcel(resourceapi.ServerGlobal, "AcademyLocationExcel")
	require.NoError(t, err)
	assert.Equal(t, "AcademyLocationExcel", glEx.FlatDataName())

	jpEx, err := table.LookupExcel(resourceapi.ServerJapan, "academylocationexcel")
	require.NoError(t, err)
	assert.Equal(t, "AcademyLocationExcel", jpEx.FlatDataName())

	_, err = table.LookupFlatData(resourceapi.ServerUnknown, "constcommonexceltable.bytes")
	require.ErrorIs(t, err, table.ErrUnknownServer)

	_, err = table.LookupExcel(resourceapi.Server("invalid"), "AcademyLocationExcel")
	require.ErrorIs(t, err, table.ErrUnknownServer)

	_, err = table.LookupFlatData(resourceapi.ServerJapan, "nonexistent_table.bytes")
	require.ErrorIs(t, err, table.ErrSchemaNotFound)

	_, err = table.LookupExcel(resourceapi.ServerGlobal, "NonExistentExcel")
	require.ErrorIs(t, err, table.ErrSchemaNotFound)
}

func TestXORReader(t *testing.T) {
	t.Parallel()

	t.Run("round-trip and unwrapped EOF", func(t *testing.T) {
		t.Parallel()
		plain := []byte("hello blue archive flatbuffers")
		key := []byte{0x12, 0x34, 0x56}
		encrypted := fbsutils.XorBytes(plain, key)

		xr := table.NewXORReader(bytes.NewReader(encrypted), key)
		got, err := io.ReadAll(xr)
		require.NoError(t, err)
		assert.Equal(t, plain, got)

		var buf [4]byte
		n, eofErr := xr.Read(buf[:])
		assert.Equal(t, 0, n)
		assert.Equal(t, io.EOF, eofErr)
	})

	t.Run("empty key passes through without panic", func(t *testing.T) {
		t.Parallel()
		plain := []byte("unchanged")
		xr := table.NewXORReader(bytes.NewReader(plain), nil)
		got, err := io.ReadAll(xr)
		require.NoError(t, err)
		assert.Equal(t, plain, got)
	})
}

func TestFlatDataCodecRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// ConstCommon uses negative modulus (-9), so negative decoded float (-0.25)
	// encodes to a positive wire value (+22500) that round-trips cleanly.
	orig := &japanflatdata.ConstCommonExcelTableDto{
		DataList: []japanflatdata.ConstCommonExcelDto{
			{
				CampaignMainStageMaxRank: 99,
				AccountMaxLevel:          90,
				UILabelCharacterWrap:     "hello-wrap",
				CafeCameraDragThreshold:  -0.25,
			},
		},
	}
	wire, err := table.MarshalSafe(orig)
	require.NoError(t, err)
	encrypted := table.EncryptFlatDataBytes(orig, wire)

	require.NoError(t, table.VerifyFlatDataRoundTrip(resourceapi.ServerJapan, "constcommonexceltable.bytes", encrypted))

	jsonBytes, err := table.DecodeFlatDataToJSON(ctx, resourceapi.ServerJapan, "constcommonexceltable.bytes", encrypted)
	require.NoError(t, err)

	var edited map[string]any
	require.NoError(t, json.Unmarshal(jsonBytes, &edited))
	rows, ok := edited["data_list"].([]any)
	require.True(t, ok)
	require.Len(t, rows, 1)
	row0, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 90.0, row0["account_max_level"], 0.001)
	row0["account_max_level"] = 95

	editedJSON, err := json.MarshalIndent(edited, "", "  ")
	require.NoError(t, err)

	reencrypted, err := table.EncodeFlatDataFromJSON(resourceapi.ServerJapan, "constcommonexceltable.bytes", editedJSON)
	require.NoError(t, err)

	roundTrippedJSON, err := table.DecodeFlatDataToJSON(
		ctx,
		resourceapi.ServerJapan,
		"constcommonexceltable.bytes",
		reencrypted,
	)
	require.NoError(t, err)

	var decodedBack japanflatdata.ConstCommonExcelTableDto
	require.NoError(t, json.Unmarshal(roundTrippedJSON, &decodedBack))
	require.Len(t, decodedBack.DataList, 1)
	assert.Equal(t, int32(95), decodedBack.DataList[0].AccountMaxLevel)
	assert.Equal(t, "hello-wrap", decodedBack.DataList[0].UILabelCharacterWrap)
	assert.InDelta(t, float32(-0.25), decodedBack.DataList[0].CafeCameraDragThreshold, 1e-5)
}

func TestFlatDataStrictJSONStreamAndPanicRecovery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// DecodeFlatDataStream does not consume reader when schema is missing.
	unread := bytes.NewBufferString("raw-unknown-payload")
	_, err := table.DecodeFlatDataStream(ctx, resourceapi.ServerJapan, "unknown.bytes", unread)
	require.ErrorIs(t, err, table.ErrSchemaNotFound)
	assert.Equal(t, "raw-unknown-payload", unread.String())

	// Strict JSON rejects unknown fields and trailing tokens.
	_, err = table.EncodeFlatDataFromJSON(
		resourceapi.ServerJapan,
		"constcommonexceltable.bytes",
		[]byte(`{"data_list":[],"typo_field":1}`),
	)
	require.Error(t, err)

	_, err = table.EncodeFlatDataFromJSON(
		resourceapi.ServerJapan,
		"constcommonexceltable.bytes",
		[]byte(`{"data_list":[]} {"extra":1}`),
	)
	require.Error(t, err)

	// Reject top-level JSON null and non-object documents for both FlatData and Excel encoders.
	for _, invalidDoc := range []string{"", "   ", "null", "[]", "123", `"text"`, "true"} {
		_, err = table.EncodeFlatDataFromJSON(
			resourceapi.ServerJapan,
			"constcommonexceltable.bytes",
			[]byte(invalidDoc),
		)
		require.Error(t, err, "flatdata doc=%q", invalidDoc)

		_, err = table.EncodeExcelRowFromJSON(
			resourceapi.ServerJapan,
			"AcademyLocationExcel",
			[]byte(invalidDoc),
		)
		require.Error(t, err, "excel doc=%q", invalidDoc)
	}

	// Panic recovery on truncated FlatBuffer bytes returns ErrFlatbufferUnmarshal.
	_, err = table.DecodeFlatDataToJSON(ctx, resourceapi.ServerJapan, "constcommonexceltable.bytes", []byte{1, 2})
	require.ErrorIs(t, err, table.ErrFlatbufferUnmarshal)
}

func TestVerifyRoundTripAcceptsEncodedIntegerZero(t *testing.T) {
	t.Parallel()

	// Reproduce C# FlatBuffers output on defaultcharacterexceltable.bytes where
	// logical 0 is stored on wire as (0 XOR tableKey) while Go Marshal omits 0.
	key := fbsutils.CreateTableKey("DefaultCharacter")
	encodedZeroI32 := int32(binary.LittleEndian.Uint32(key[:4]))
	require.NotZero(t, encodedZeroI32)
	require.Zero(t, fbsutils.Decode(encodedZeroI32, key))

	rawTable := &japanflatdata.DefaultCharacterExcelTableDto{
		DataList: []japanflatdata.DefaultCharacterExcelDto{
			{
				CharacterID: fbsutils.Encode(int64(10000), key),
				Level:       fbsutils.Encode(int32(1), key),
				Exp:         encodedZeroI32,
				FavorExp:    encodedZeroI32,
			},
		},
	}
	rawTable.InitKey([]byte{})
	origWire, err := rawTable.Marshal()
	require.NoError(t, err)

	encrypted := table.EncryptFlatDataBytes(rawTable, origWire)
	err = table.VerifyFlatDataRoundTrip(resourceapi.ServerJapan, "defaultcharacterexceltable.bytes", encrypted)
	require.NoError(t, err)
}

type syntheticRoundTripDto struct {
	fbsutils.FlatBuffer
	Val      int32   `json:"val"`
	Ratio    float32 `json:"ratio"`
	dropVal  bool
	driftF32 float32
}

func (*syntheticRoundTripDto) FlatDataName() string {
	return "SyntheticRoundTrip"
}

func (s *syntheticRoundTripDto) Marshal() ([]byte, error) {
	val := s.Val
	if s.dropVal {
		val = 0
	}
	return buildSyntheticFlatBuffer(val, s.Ratio+s.driftF32), nil
}

func (s *syntheticRoundTripDto) Unmarshal(data []byte) error {
	s.Val, s.Ratio = readSyntheticFlatBuffer(data)
	return nil
}

func TestVerifyWireRoundTripRejectsNonzeroIntDropAndTightFloatDrift(t *testing.T) {
	t.Parallel()

	orig := &syntheticRoundTripDto{Val: 5, Ratio: 1.0}
	origWire, err := orig.Marshal()
	require.NoError(t, err)

	// Valid control passes.
	err = table.VerifyWireRoundTrip(func() fbsutils.FlatData {
		return &syntheticRoundTripDto{}
	}, "synthetic", origWire)
	require.NoError(t, err)

	// Genuine nonzero-to-zero integer drift (5 -> 0) MUST be rejected.
	err = table.VerifyWireRoundTrip(func() fbsutils.FlatData {
		return &syntheticRoundTripDto{dropVal: true}
	}, "synthetic", origWire)
	require.ErrorIs(t, err, table.ErrRoundTripMismatch)
	var rtErr *table.RoundTripError
	require.ErrorAs(t, err, &rtErr)
	assert.Equal(t, "val", rtErr.Field)

	// Float32 drift of 1e-6 exceeds tightened 2^-22 (~2.38e-7) and MUST be rejected.
	err = table.VerifyWireRoundTrip(func() fbsutils.FlatData {
		return &syntheticRoundTripDto{driftF32: 1e-6}
	}, "synthetic", origWire)
	require.ErrorIs(t, err, table.ErrRoundTripMismatch)
	require.ErrorAs(t, err, &rtErr)
	assert.Equal(t, "ratio", rtErr.Field)

	// Float32 rounding within 2^-23 (~1.19e-7 <= 2^-22) is accepted.
	err = table.VerifyWireRoundTrip(func() fbsutils.FlatData {
		return &syntheticRoundTripDto{driftF32: float32(math.Ldexp(1, -23))}
	}, "synthetic", origWire)
	require.NoError(t, err)
}

func TestVerifyRoundTripCatchesNegativeFloatAsymmetry(t *testing.T) {
	t.Parallel()

	// Construct a raw wire FlatBuffer containing a negative wire float32 (-135000000),
	// reproducing the exact bluearchive-fbs-utils decode/encode asymmetry.
	rawTable := &japanflatdata.ConstCommonExcelTableDto{
		DataList: []japanflatdata.ConstCommonExcelDto{
			{
				AccountMaxLevel:         90,
				CafeCameraDragThreshold: -135000000,
			},
		},
	}
	rawTable.InitKey([]byte{})
	origWire, err := rawTable.Marshal()
	require.NoError(t, err)

	// Control check: JSON-only round-trip appears to match (~-1.35e8 within float32 ULP)
	// while the wire float silently explodes from -1.35e8 to +1.215e13.
	normalDecode := &japanflatdata.ConstCommonExcelTableDto{}
	require.NoError(t, normalDecode.Unmarshal(origWire))
	reencWire, err := normalDecode.Marshal()
	require.NoError(t, err)
	reDecoded := &japanflatdata.ConstCommonExcelTableDto{}
	require.NoError(t, reDecoded.Unmarshal(reencWire))
	assert.InDelta(t, float32(-135000000), reDecoded.DataList[0].CafeCameraDragThreshold, 100.0)

	// Wire-level round-trip verifier MUST catch this and name the exact field.
	encrypted := table.EncryptFlatDataBytes(rawTable, origWire)
	err = table.VerifyFlatDataRoundTrip(resourceapi.ServerJapan, "constcommonexceltable.bytes", encrypted)
	require.ErrorIs(t, err, table.ErrRoundTripMismatch)

	var rtErr *table.RoundTripError
	require.ErrorAs(t, err, &rtErr)
	assert.Equal(t, "data_list[0].cafe_camera_drag_threshold", rtErr.Field)
}

func TestExcelRowCodecAndRoundTripGlobalAndJapan(t *testing.T) {
	t.Parallel()

	t.Run("japan excel row round-trip", func(t *testing.T) {
		t.Parallel()
		row := &japanexcel.AcademyLocationExcelDto{
			ID:              101,
			LocalizeEtcID:   202,
			PrefabPath:      "Prefabs/Academy/Loc1",
			IconImagePath:   "Icons/Loc1",
			OpenTeacherRank: 5,
		}
		wire, err := row.Marshal()
		require.NoError(t, err)

		require.NoError(t, table.VerifyExcelRowRoundTrip(resourceapi.ServerJapan, "AcademyLocationExcel", wire))

		decoded, err := table.DecodeExcelRow(resourceapi.ServerJapan, "AcademyLocationExcel", wire)
		require.NoError(t, err)
		jsonBytes, err := json.Marshal(decoded)
		require.NoError(t, err)

		reWire, err := table.EncodeExcelRowFromJSON(resourceapi.ServerJapan, "AcademyLocationExcel", jsonBytes)
		require.NoError(t, err)
		require.NoError(t, table.VerifyExcelRowRoundTrip(resourceapi.ServerJapan, "AcademyLocationExcel", reWire))

		decodedAgain, err := table.DecodeExcelRow(resourceapi.ServerJapan, "AcademyLocationExcel", reWire)
		require.NoError(t, err)
		got, ok := decodedAgain.(*japanexcel.AcademyLocationExcelDto)
		require.True(t, ok)
		assert.Equal(t, int64(101), got.ID)
		assert.Equal(t, "Prefabs/Academy/Loc1", got.PrefabPath)
	})

	t.Run("global excel and flatdata round-trip", func(t *testing.T) {
		t.Parallel()
		row := &globalexcel.AcademyLocationExcelDto{
			ID:              303,
			LocalizeEtcID:   404,
			PrefabPath:      "Prefabs/Global/Loc",
			OpenTeacherRank: 8,
		}
		wire, err := row.Marshal()
		require.NoError(t, err)
		require.NoError(t, table.VerifyExcelRowRoundTrip(resourceapi.ServerGlobal, "AcademyLocationExcel", wire))

		glTable := &globalflatdata.ConstCommonExcelTableDto{
			DataList: []globalflatdata.ConstCommonExcelDto{
				{AccountMaxLevel: 85},
			},
		}
		glWire, err := glTable.Marshal()
		require.NoError(t, err)
		glEnc := table.EncryptFlatDataBytes(glTable, glWire)
		err = table.VerifyFlatDataRoundTrip(resourceapi.ServerGlobal, "constcommonexceltable.bytes", glEnc)
		require.NoError(t, err)
	})
}

type stubMarshalFlatData struct {
	fbsutils.FlatBuffer
	name      string
	out       []byte
	err       error
	panicWith any
}

func (s *stubMarshalFlatData) FlatDataName() string {
	return s.name
}

func (s *stubMarshalFlatData) Marshal() ([]byte, error) {
	if s.panicWith != nil {
		panic(s.panicWith)
	}
	return s.out, s.err
}

func (*stubMarshalFlatData) Unmarshal([]byte) error {
	return nil
}

func TestMarshalSafeSuccessErrorAndPanic(t *testing.T) {
	t.Parallel()

	t.Run("success returns marshaled bytes", func(t *testing.T) {
		t.Parallel()
		want := []byte{0xde, 0xad, 0xbe, 0xef}
		got, err := table.MarshalSafe(&stubMarshalFlatData{
			name: "StubSuccess",
			out:  want,
		})
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("ordinary marshal error returns nil bytes and wrapped sentinel", func(t *testing.T) {
		t.Parallel()
		cause := errors.New("encode failed")
		got, err := table.MarshalSafe(&stubMarshalFlatData{
			name: "StubError",
			out:  []byte("partial-must-not-leak"),
			err:  cause,
		})
		require.ErrorIs(t, err, table.ErrFlatbufferMarshal)
		require.ErrorIs(t, err, cause)
		assert.Nil(t, got)
	})

	t.Run("marshal panic returns nil bytes and wrapped sentinel", func(t *testing.T) {
		t.Parallel()
		got, err := table.MarshalSafe(&stubMarshalFlatData{
			name:      "StubPanic",
			out:       []byte("partial-must-not-leak"),
			panicWith: "bounds overflow",
		})
		require.ErrorIs(t, err, table.ErrFlatbufferMarshal)
		assert.Contains(t, err.Error(), "StubPanic")
		assert.Contains(t, err.Error(), "bounds overflow")
		assert.Nil(t, got)
	})
}
