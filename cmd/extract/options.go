package extract

import (
	"encoding/base64"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type options struct {
	server      string
	inputPath   string
	outputPath  string
	key         string
	keyStdin    bool
	catalogPath string
}

func (o *options) Validate() error {
	if o.inputPath == "" {
		return ErrInvalidInputPath
	}

	if o.outputPath == "" {
		return ErrInvalidOutputPath
	}

	if o.server == "" || !resourceapi.GetServer(o.server).IsValid() {
		return ErrInvalidServer
	}

	if o.catalogPath != "" && (o.key != "" || o.keyStdin) {
		return ErrConflictingCatalogFlags
	}

	if o.key != "" && o.keyStdin {
		return ErrConflictingKeyFlags
	}

	// It must be a non-empty base64-encoded string if the key is provided.
	if o.key != "" {
		decoded, err := base64.StdEncoding.DecodeString(o.key)
		if err != nil || len(decoded) == 0 {
			return ErrInvalidKey
		}
	}

	return nil
}
