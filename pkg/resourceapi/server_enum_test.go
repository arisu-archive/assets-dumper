package resourceapi_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

func TestGetServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  resourceapi.Server
	}{
		{name: "global short g", input: "g", want: resourceapi.ServerGlobal},
		{name: "global short gl", input: "gl", want: resourceapi.ServerGlobal},
		{name: "global full", input: "global", want: resourceapi.ServerGlobal},
		{name: "japan short j", input: "j", want: resourceapi.ServerJapan},
		{name: "japan short jp", input: "jp", want: resourceapi.ServerJapan},
		{name: "japan full", input: "japan", want: resourceapi.ServerJapan},
		{name: "invalid name", input: "invalid", want: resourceapi.ServerUnknown},
		{name: "empty string", input: "", want: resourceapi.ServerUnknown},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, resourceapi.GetServer(tc.input))
		})
	}
}

func TestServerIsValid(t *testing.T) {
	t.Parallel()

	assert.True(t, resourceapi.ServerGlobal.IsValid())
	assert.True(t, resourceapi.ServerJapan.IsValid())
	assert.False(t, resourceapi.ServerUnknown.IsValid())
	assert.False(t, resourceapi.Server("random").IsValid())
}
