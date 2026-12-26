package configcenter

import (
	_ "embed"

	"hiops/internal/httpx"
)

const DictionaryPath = httpx.LegacyPrefix + "/system/api/dictionary"

//go:embed dictionary.sql
var DictionarySchema string
