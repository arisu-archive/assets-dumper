package table

import (
	"fmt"
	"path"
	"strings"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"

	globalexcel "github.com/arisu-archive/arona-flatbuffers/go/excel"
	globalflatdata "github.com/arisu-archive/arona-flatbuffers/go/flatdata"
	fbsutils "github.com/arisu-archive/bluearchive-fbs-utils"
	japanexcel "github.com/arisu-archive/plana-flatbuffers/go/excel"
	japanflatdata "github.com/arisu-archive/plana-flatbuffers/go/flatdata"
)

// FlatDataLookupKey normalizes an archive entry name (for example "ConstCommonExcelTable.bytes")
// into the lowercase registry key expected by generated FlatData lookup tables.
func FlatDataLookupKey(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, path.Ext(name)))
}

// ExcelStructName converts an ExcelDB SQLite table name (for example "Academy_LocationDBSchema")
// into its corresponding Excel FlatBuffers struct name ("AcademyLocationExcel").
func ExcelStructName(sqliteTableName string) string {
	return strings.ReplaceAll(strings.TrimSuffix(sqliteTableName, "DBSchema")+"Excel", "_", "")
}

// LookupFlatData returns a fresh FlatData schema instance for a ZIP .bytes table
// on server, or ErrUnknownServer / ErrSchemaNotFound on failure.
func LookupFlatData(server resourceapi.Server, name string) (fbsutils.FlatData, error) {
	key := FlatDataLookupKey(name)
	var schema fbsutils.FlatData
	switch server {
	case resourceapi.ServerGlobal:
		schema = globalflatdata.GetFlatDataByName(key)
	case resourceapi.ServerJapan:
		schema = japanflatdata.GetFlatDataByName(key)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownServer, server)
	}
	if schema == nil {
		return nil, fmt.Errorf("%w: %s", ErrSchemaNotFound, name)
	}
	return schema, nil
}

// LookupExcel returns a fresh Excel row schema instance for an ExcelDB table
// on server, or ErrUnknownServer / ErrSchemaNotFound on failure.
func LookupExcel(server resourceapi.Server, name string) (fbsutils.FlatData, error) {
	key := strings.ToLower(name)
	var schema fbsutils.FlatData
	switch server {
	case resourceapi.ServerGlobal:
		schema = globalexcel.GetFlatDataByName(key)
	case resourceapi.ServerJapan:
		schema = japanexcel.GetFlatDataByName(key)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownServer, server)
	}
	if schema == nil {
		return nil, fmt.Errorf("%w: %s", ErrSchemaNotFound, name)
	}
	return schema, nil
}
