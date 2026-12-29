package battle_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/battle"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func TestIsBattleDBAndValidation(t *testing.T) {
	t.Parallel()

	assert.True(t, battle.IsBattleDB("/data/LogicEffectDataDBSchema.db"))
	assert.True(t, battle.IsBattleDB("LevelSkillDataDBSchema.DB"))
	assert.True(t, battle.IsBattleDB("SkillVisualEffectDataDBSchema.db"))
	assert.False(t, battle.IsBattleDB("ExcelDB.db"))
	assert.False(t, battle.IsBattleDB("LogicEffectDataDBSchema.zip"))

	err := battle.Extract(context.Background(), battle.ExtractConfig{
		Server:    resourceapi.ServerJapan,
		InputPath: filepath.Join(t.TempDir(), "ExcelDB.db"),
		OutputDir: t.TempDir(),
		Key:       []byte("secret"),
	})
	require.ErrorIs(t, err, battle.ErrInvalidMetadata)

	err = battle.Extract(context.Background(), battle.ExtractConfig{
		Server:    resourceapi.ServerUnknown,
		InputPath: filepath.Join(t.TempDir(), "LogicEffectDataDBSchema.db"),
		OutputDir: t.TempDir(),
		Key:       []byte("secret"),
	})
	require.ErrorIs(t, err, resourceapi.ErrInvalidServer)
}
