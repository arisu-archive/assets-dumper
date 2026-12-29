package table

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
)

type xorReader struct {
	r   io.Reader
	pos int
	key []byte
}

// NewXORReader wraps r and XORs every read byte with key cyclically.
// An empty key passes bytes through unchanged. io.EOF is returned unwrapped.
func NewXORReader(r io.Reader, key []byte) io.Reader {
	return &xorReader{r: r, key: key}
}

func (r *xorReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 && len(r.key) > 0 {
		keyOffset := r.pos % len(r.key)
		for i := range n {
			p[i] ^= r.key[(keyOffset+i)%len(r.key)]
		}
		r.pos += n
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			return n, io.EOF
		}
		return n, fmt.Errorf("read xor stream: %w", err)
	}
	return n, nil
}

// DecryptFlatDataBytes XOR-decrypts an encrypted FlatData .bytes payload using
// the length-derived key for schema.
func DecryptFlatDataBytes(schema fbsutils.FlatData, encrypted []byte) []byte {
	key := fbsutils.CreateKey(schema.FlatDataName(), uint64(len(encrypted)))
	return fbsutils.XorBytes(encrypted, key)
}

// EncryptFlatDataBytes XOR-encrypts a marshaled FlatData wire payload using
// the length-derived key for schema.
func EncryptFlatDataBytes(schema fbsutils.FlatData, plain []byte) []byte {
	key := fbsutils.CreateKey(schema.FlatDataName(), uint64(len(plain)))
	return fbsutils.XorBytes(plain, key)
}

// UnmarshalSafe calls t.Unmarshal(wire) while recovering any FlatBuffers bounds
// panic into an error wrapping ErrFlatbufferUnmarshal.
func UnmarshalSafe(t fbsutils.FlatData, wire []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: panic in %s: %v", ErrFlatbufferUnmarshal, t.FlatDataName(), r)
		}
	}()
	if uErr := t.Unmarshal(wire); uErr != nil {
		return fmt.Errorf("%w: %w", ErrFlatbufferUnmarshal, uErr)
	}
	return nil
}

// MarshalSafe calls t.Marshal() while recovering any FlatBuffers panic into an
// error wrapping ErrFlatbufferMarshal.
func MarshalSafe(t fbsutils.FlatData) ([]byte, error) {
	var data []byte
	if err := marshalSafeInto(t, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func marshalSafeInto(t fbsutils.FlatData, dst *[]byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			*dst = nil
			err = fmt.Errorf("%w: panic in %s: %v", ErrFlatbufferMarshal, t.FlatDataName(), r)
		}
	}()
	data, mErr := t.Marshal()
	if mErr != nil {
		return fmt.Errorf("%w: %w", ErrFlatbufferMarshal, mErr)
	}
	*dst = data
	return nil
}

// DecodeFlatDataToJSON decrypts and unmarshals an encrypted FlatData .bytes buffer
// into 2-space-indented JSON matching the historical extract output format.
func DecodeFlatDataToJSON(
	ctx context.Context,
	server resourceapi.Server,
	name string,
	encrypted []byte,
) ([]byte, error) {
	schema, err := LookupFlatData(server, name)
	if err != nil {
		return nil, err
	}
	return decodeFlatDataWithSchema(ctx, schema, encrypted)
}

// DecodeFlatDataStream validates that a FlatData schema exists before reading r,
// then decrypts and marshals the payload to 2-space-indented JSON.
// When no schema exists for name, r is left unread and ErrSchemaNotFound is returned.
func DecodeFlatDataStream(
	ctx context.Context,
	server resourceapi.Server,
	name string,
	r io.Reader,
) ([]byte, error) {
	schema, err := LookupFlatData(server, name)
	if err != nil {
		return nil, err
	}
	encrypted, readErr := io.ReadAll(r)
	if readErr != nil {
		return nil, fmt.Errorf("read encrypted flatdata %q: %w", name, readErr)
	}
	return decodeFlatDataWithSchema(ctx, schema, encrypted)
}

func decodeFlatDataWithSchema(
	ctx context.Context,
	schema fbsutils.FlatData,
	encrypted []byte,
) ([]byte, error) {
	wire := DecryptFlatDataBytes(schema, encrypted)
	if err := UnmarshalSafe(schema, wire); err != nil {
		logging.FromContext(ctx).WarnContext(
			ctx,
			"failed to unmarshal flatbuffer",
			"name", schema.FlatDataName(),
			"error", err,
		)
		return nil, err
	}
	jsonData, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal flatbuffer %q to JSON: %w", schema.FlatDataName(), err)
	}
	return jsonData, nil
}

// EncodeFlatDataFromJSON strictly decodes JSON into the named FlatData schema,
// marshals it to FlatBuffers wire format, and XOR-encrypts it for ZIP storage.
func EncodeFlatDataFromJSON(server resourceapi.Server, name string, jsonData []byte) ([]byte, error) {
	schema, err := LookupFlatData(server, name)
	if err != nil {
		return nil, err
	}
	if decErr := decodeStrictJSON(jsonData, schema); decErr != nil {
		return nil, fmt.Errorf("decode JSON for %q: %w", name, decErr)
	}
	wire, err := MarshalSafe(schema)
	if err != nil {
		return nil, err
	}
	return EncryptFlatDataBytes(schema, wire), nil
}

// DecodeExcelRow unmarshals a single ExcelDB FlatBuffers row blob into its schema DTO.
func DecodeExcelRow(server resourceapi.Server, excelName string, wire []byte) (fbsutils.FlatData, error) {
	schema, err := LookupExcel(server, excelName)
	if err != nil {
		return nil, err
	}
	if uErr := UnmarshalSafe(schema, wire); uErr != nil {
		return nil, uErr
	}
	return schema, nil
}

// EncodeExcelRowFromJSON strictly decodes a single ExcelDB row JSON object into
// its schema DTO and marshals it to FlatBuffers wire bytes.
func EncodeExcelRowFromJSON(server resourceapi.Server, excelName string, jsonData []byte) ([]byte, error) {
	schema, err := LookupExcel(server, excelName)
	if err != nil {
		return nil, err
	}
	if decErr := decodeStrictJSON(jsonData, schema); decErr != nil {
		return nil, fmt.Errorf("decode excel row JSON for %q: %w", excelName, decErr)
	}
	return MarshalSafe(schema)
}

func decodeStrictJSON(data []byte, dst any) error {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) == 0 {
		return errors.New("JSON payload is empty")
	}
	if trimmed[0] != '{' {
		return errors.New("JSON payload must be a top-level object")
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("parse JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON content")
		}
		return fmt.Errorf("unexpected trailing JSON content: %w", err)
	}
	return nil
}
