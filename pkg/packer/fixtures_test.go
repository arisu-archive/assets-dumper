package packer_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	flatbuffers "github.com/google/flatbuffers/go"

	"github.com/arisu-archive/assets-dumper/internal/table"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func buildMissingSlotMinigameCard(t *testing.T) []byte {
	t.Helper()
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
	b.Finish(b.EndObject())

	schema, err := table.LookupFlatData(resourceapi.ServerJapan, "minigamecardexceltable.bytes")
	require.NoError(t, err)
	return table.EncryptFlatDataBytes(schema, b.FinishedBytes())
}

func buildRawStringAnimatorData(t *testing.T) []byte {
	t.Helper()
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
	b.Finish(b.EndObject())

	schema, err := table.LookupFlatData(resourceapi.ServerJapan, "animatordatatable.bytes")
	require.NoError(t, err)
	return table.EncryptFlatDataBytes(schema, b.FinishedBytes())
}

func buildExtraSlotGachaRow() []byte {
	b := flatbuffers.NewBuilder(256)
	b.StartObject(12)
	b.PrependInt64Slot(0, 8001, 0)
	b.PrependInt64Slot(1, 8002, 0)
	b.PrependInt64Slot(2, 8003, 0)
	b.PrependInt64Slot(11, 999999, 0)
	b.Finish(b.EndObject())
	return b.FinishedBytes()
}
