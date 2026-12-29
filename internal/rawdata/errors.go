package rawdata

import "errors"

// ErrCatalogMismatch indicates an archive or its contents disagree with the supplied TableCatalog.
var ErrCatalogMismatch = errors.New("archive does not match table catalog")
