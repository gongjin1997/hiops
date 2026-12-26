package configcenter

import (
	_ "embed"
)

//go:embed dictionary.sql
var DictionarySchema string
