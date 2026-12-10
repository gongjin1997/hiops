package software_test

import (
	"encoding/json"
	"fmt"

	"hiops/internal/software"
)

const (
	Prefix           = software.Prefix
	RecordPrefix     = software.RecordPrefix
	RepositoryPrefix = software.RepositoryPrefix
	TransferPrefix   = software.TransferPrefix
	Schema           = software.Schema
	RecordSchema     = software.RecordSchema
	stagePrefix      = software.StagePrefix
	stageMarker      = software.StageMarker
	retention        = software.Retention
)

var (
	Register              = software.Register
	NewStore              = software.NewStore
	IsRead                = software.IsRead
	UnifiedArtifactSchema = software.UnifiedArtifactSchema
	newStage              = software.NewStage
	sweep                 = software.SweepStageDir
)

type (
	Options = software.Options
	File    = software.File
	values  = map[string]any
)

func stringValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func jsonBytes(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
