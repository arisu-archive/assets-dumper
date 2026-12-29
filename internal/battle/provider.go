package battle

import (
	"fmt"
	"reflect"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	aronabattle "github.com/arisu-archive/arona-dao/battle"
	planabattle "github.com/arisu-archive/plana-dao/battle"
)

type daoProvider interface {
	DecodeLogicEffect(data []byte) (any, error)
	DecodeSkillLogic(data []byte) (any, error)
	DecodeSkillVisual(data []byte) (any, error)
}

type japanDAOProvider struct{}

func (japanDAOProvider) DecodeLogicEffect(data []byte) (any, error) {
	decoded, err := planabattle.DecodeLogicEffect(data)
	if err != nil {
		return nil, fmt.Errorf("decode japan logic effect DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

func (japanDAOProvider) DecodeSkillLogic(data []byte) (any, error) {
	decoded, err := planabattle.DecodeSkillLogic(data)
	if err != nil {
		return nil, fmt.Errorf("decode japan skill logic DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

func (japanDAOProvider) DecodeSkillVisual(data []byte) (any, error) {
	decoded, err := planabattle.DecodeSkillVisual(data)
	if err != nil {
		return nil, fmt.Errorf("decode japan skill visual DAO: %w", err)
	}
	if decoded == nil {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

type globalDAOProvider struct{}

func (globalDAOProvider) DecodeLogicEffect(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeLogicEffect(data)
	if err != nil {
		return nil, fmt.Errorf("decode global logic effect DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

func (globalDAOProvider) DecodeSkillLogic(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeSkillLogic(data)
	if err != nil {
		return nil, fmt.Errorf("decode global skill logic DAO: %w", err)
	}
	if isNilPayload(decoded) {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

func (globalDAOProvider) DecodeSkillVisual(data []byte) (any, error) {
	decoded, err := aronabattle.DecodeSkillVisual(data)
	if err != nil {
		return nil, fmt.Errorf("decode global skill visual DAO: %w", err)
	}
	if decoded == nil {
		return nil, ErrNilPayload
	}
	return decoded, nil
}

func providerForServer(server resourceapi.Server) (daoProvider, error) {
	switch server {
	case resourceapi.ServerJapan:
		return japanDAOProvider{}, nil
	case resourceapi.ServerGlobal:
		return globalDAOProvider{}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported battle DAO server %s", resourceapi.ErrInvalidServer, server)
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
