package table_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	flatbuffers "github.com/google/flatbuffers/go"
)

func TestVerifyRoundTripCatchesMissingSchemaFields(t *testing.T) {
	t.Parallel()

	// MinigameCardExcelDto only defines 1 field (slot 0: None []CCGCharacterType).
	// Build a binary whose element vtable has 2 populated slots (slot 0 + unknown slot 1).
	b := flatbuffers.NewBuilder(256)
	b.StartVector(4, 1, 4)
	b.PrependInt32(1)
	noneVec := b.EndVector(1)

	b.StartObject(2)
	b.PrependUOffsetTSlot(0, noneVec, 0)
	b.PrependInt64Slot(1, 987654321, 0)
	elem := b.EndObject()

	b.StartVector(4, 1, 4)
	b.PrependUOffsetT(elem)
	dataList := b.EndVector(1)

	b.StartObject(1)
	b.PrependUOffsetTSlot(0, dataList, 0)
	root := b.EndObject()
	b.Finish(root)
	origWire := b.FinishedBytes()

	schema, err := table.LookupFlatData(resourceapi.ServerJapan, "minigamecardexceltable.bytes")
	require.NoError(t, err)
	encrypted := table.EncryptFlatDataBytes(schema, origWire)

	err = table.VerifyFlatDataRoundTrip(resourceapi.ServerJapan, "minigamecardexceltable.bytes", encrypted)
	require.ErrorIs(t, err, table.ErrRoundTripMismatch)

	var rtErr *table.RoundTripError
	require.ErrorAs(t, err, &rtErr)
	assert.Contains(t, rtErr.Field, "data_list[0]")
	assert.Contains(t, rtErr.Reason, "slot 1")
}

func TestVerifyRoundTripCatchesWireStringCorruption(t *testing.T) {
	t.Parallel()

	// AnimatorData has slot 0 = DefaultStateName, slot 1 = Name, slot 2 = DataList.
	// Plain text "Idle" is not valid XOR+UTF16LE base64 and drifts on round-trip.
	b := flatbuffers.NewBuilder(256)
	rawStateName := b.CreateString("Idle")
	rawName := b.CreateString("HeroAnim")
	b.StartObject(3)
	b.PrependUOffsetTSlot(0, rawStateName, 0)
	b.PrependUOffsetTSlot(1, rawName, 0)
	elem := b.EndObject()

	b.StartVector(4, 1, 4)
	b.PrependUOffsetT(elem)
	list := b.EndVector(1)

	b.StartObject(1)
	b.PrependUOffsetTSlot(0, list, 0)
	root := b.EndObject()
	b.Finish(root)
	origWire := b.FinishedBytes()

	schema, err := table.LookupFlatData(resourceapi.ServerJapan, "animatordatatable.bytes")
	require.NoError(t, err)
	encrypted := table.EncryptFlatDataBytes(schema, origWire)

	err = table.VerifyFlatDataRoundTrip(resourceapi.ServerJapan, "animatordatatable.bytes", encrypted)
	require.ErrorIs(t, err, table.ErrRoundTripMismatch)

	var rtErr *table.RoundTripError
	require.ErrorAs(t, err, &rtErr)
	assert.Equal(t, "data_list[0].default_state_name", rtErr.Field)
}

func buildSyntheticFlatBuffer(val int32, ratio float32) []byte {
	b := flatbuffers.NewBuilder(64)
	b.StartObject(2)
	b.PrependInt32Slot(0, val, 0)
	b.PrependFloat32Slot(1, ratio, 0)
	b.Finish(b.EndObject())
	return b.FinishedBytes()
}

func readSyntheticFlatBuffer(data []byte) (int32, float32) {
	tab := flatbuffers.Table{
		Bytes: data,
		Pos:   flatbuffers.GetUOffsetT(data),
	}
	var val int32
	var ratio float32
	if o := flatbuffers.UOffsetT(tab.Offset(4)); o != 0 {
		val = tab.GetInt32(o + tab.Pos)
	}
	if o := flatbuffers.UOffsetT(tab.Offset(6)); o != 0 {
		ratio = tab.GetFloat32(o + tab.Pos)
	}
	return val, ratio
}
