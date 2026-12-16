package extractor

import (
	"fmt"
	"reflect"

	aronabattle "github.com/arisu-archive/arona-dao/battle"
	planabattle "github.com/arisu-archive/plana-dao/battle"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// BattleDAOProvider decodes region-specific MemoryPack battle DAO payloads.
type BattleDAOProvider interface {
	DecodeLogicEffect(data []byte) (any, error)
	DecodeSkillLogic(data []byte) (any, error)
	DecodeSkillVisual(data []byte) (any, error)
}

// JapanBattleDAOProvider implements BattleDAOProvider using plana-dao/battle.
type JapanBattleDAOProvider struct{}

// DecodeLogicEffect decodes a Japan LogicEffectDAO MemoryPack payload.
func (JapanBattleDAOProvider) DecodeLogicEffect(data []byte) (any, error) {
	decoded, err := planabattle.DecodeLogicEffect(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode japan logic effect DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

// DecodeSkillLogic decodes a Japan SkillLogicDAO MemoryPack payload.
func (JapanBattleDAOProvider) DecodeSkillLogic(data []byte) (any, error) {
	decoded, err := planabattle.DecodeSkillLogic(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode japan skill logic DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

// DecodeSkillVisual decodes a Japan SkillVisualDAO MemoryPack payload.
func (JapanBattleDAOProvider) DecodeSkillVisual(data []byte) (any, error) {
	decoded, err := planabattle.DecodeSkillVisual(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode japan skill visual DAO: %w", err)
	}
	if decoded == nil {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

// GlobalBattleDAOProvider implements BattleDAOProvider using arona-dao/battle.
type GlobalBattleDAOProvider struct{}

// DecodeLogicEffect decodes a Global LogicEffectDAO MemoryPack payload.
func (GlobalBattleDAOProvider) DecodeLogicEffect(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeLogicEffect(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode global logic effect DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

// DecodeSkillLogic decodes a Global SkillLogicDAO MemoryPack payload.
func (GlobalBattleDAOProvider) DecodeSkillLogic(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeSkillLogic(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode global skill logic DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

// DecodeSkillVisual decodes a Global SkillVisualDAO MemoryPack payload.
func (GlobalBattleDAOProvider) DecodeSkillVisual(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeSkillVisual(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode global skill visual DAO: %w", err)
	}
	if decoded == nil {
		return nil, ErrBattleNilPayload
	}
	return decoded, nil
}

func getBattleDAOProvider(server resourceapi.Server) (BattleDAOProvider, error) {
	switch server {
	case resourceapi.ServerJapan:
		return JapanBattleDAOProvider{}, nil
	case resourceapi.ServerGlobal:
		return GlobalBattleDAOProvider{}, nil
	default:
		return nil, fmt.Errorf("unsupported battle DAO server: %s", server)
	}
}

func isNilPayload(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
