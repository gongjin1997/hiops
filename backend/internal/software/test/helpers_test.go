package software_test

import (
	"hiops/internal/software"
)

const (
	stagePrefix = software.StagePrefix
	stageMarker = software.StageMarker
	retention   = software.Retention
)

var (
	newStage = software.NewStageForTest
	sweep    = software.SweepStageDir
)
