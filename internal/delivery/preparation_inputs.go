package delivery

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

type preparedChecks struct {
	testType, script                        *string
	deployTimeout                           *int64
	startDelay, startInterval, startTimeout *int64
	testDelay, testInterval, testMax        *int64
}

func serviceParameterInputs(ctx context.Context, tx *sql.Tx, index parameter.TemplateParameterIndex, mapping string) ([]wire.Object, error) {
	params, err := index.Parameters(ctx, tx, mapping)
	if err != nil {
		return nil, err
	}
	inputs := make([]wire.Object, 0, len(params))
	for _, row := range params {
		inputs = append(inputs, wire.Object{"name": row["keyName"], "value": row["keyValue"], "appid": row["appid"], "mapping": row["mapping"]})
	}
	return inputs, nil
}

func deployInput(row serviceTemplate, inputs []wire.Object, deployTimeout *int64) wire.Object {
	mode := row.deployMode
	if mode == "" {
		if len(row.goRelease) > 0 {
			mode = "release"
		} else {
			mode = "template"
		}
	}
	x := wire.Object{"id": row.id, "appid": row.app, "deployType": row.kind, "deployMode": mode, "serviceConfig": inputs}
	if deployTimeout != nil && *deployTimeout > 0 {
		x["deployTimeout"] = *deployTimeout
	}
	if mode == "release" && row.goRelease != nil {
		x["goRelease"] = row.goRelease
	}
	if row.name != "" {
		x["templateName"] = row.name
	}
	if strings.EqualFold(row.kind, "iac") {
		if row.version != "" {
			x["version"] = row.version
		}
	} else if row.model != "" {
		x["templateType"] = row.model
	}
	return x
}

func timingValue(value *int64, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	return *value
}

func attachCheckLabels(config wire.Object, label string) {
	if label == "" {
		return
	}
	names := []string{}
	for _, name := range strings.Split(label, ",") {
		if strings.TrimSpace(name) != "" {
			names = append(names, name)
		}
	}
	config["labels"] = names
}

func configuredChecks(ctx context.Context, tx *sql.Tx, projectType *string, v serviceTemplate, cat preparedChecks, inputs []wire.Object) (wire.Object, wire.Object, error) {
	level := "null"
	if v.level != nil {
		level = wire.Str(v.level)
	}
	labelPrefix := level + "." + v.name
	isDeploy := projectType != nil && strings.EqualFold(*projectType, "deploy")
	var startLabel, testLabel string
	var err error
	if isDeploy {
		startLabel, err = preparation.DictionaryLookup(ctx, tx, labelPrefix+".start.label")
		if err != nil {
			return nil, nil, err
		}
		testLabel, err = preparation.DictionaryLookup(ctx, tx, labelPrefix+".test.label")
		if err != nil {
			return nil, nil, err
		}
	}
	if startLabel == "" {
		startLabel, err = preparation.DictionaryLookup(ctx, tx, "schedule.start.label")
		if err != nil {
			return nil, nil, err
		}
		if startLabel == "" {
			startLabel = "核心,CORE"
		}
	}
	delay, interval, timeout := timingValue(cat.startDelay, 30), timingValue(cat.startInterval, 30), timingValue(cat.startTimeout, 480)
	startConfig := wire.Object{"testType": httpx.LegacyProbeType, "appId": v.app, "reportName": v.service + "启动", "delay": delay, "interval": interval, "timeout": timeout}
	attachCheckLabels(startConfig, startLabel)
	start := wire.Object{"config": startConfig, "delay": delay, "interval": interval, "timeout": timeout, "call": wire.EmptyObj(), "result": wire.EmptyObj(), "startSummary": wire.EmptyObj()}
	probe, script := wire.EmptyObj(), wire.EmptyObj()
	testConfig := wire.Object{httpx.LegacyProbeTestConfigKey: "skip", "scriptTestConfig": "skip", httpx.LegacyProbeTestKey: probe, "scriptTest": script}
	if cat.testType != nil {
		if strings.Contains(*cat.testType, httpx.LegacyProbeType) {
			testConfig[httpx.LegacyProbeTestConfigKey] = "require"
			probe["testType"], probe["appId"], probe["reportName"] = httpx.LegacyProbeType, v.app, v.service+"测试"
			attachCheckLabels(probe, testLabel)
		}
		if strings.Contains(*cat.testType, "SCRIPT") {
			testConfig["scriptTestConfig"] = "require"
			script["testType"], script["appId"], script["serviceConfig"] = "SCRIPT", v.app, inputs
			if cat.script != nil {
				script["testScriptId"] = *cat.script
			}
		}
	}
	test := wire.Object{
		"config": testConfig, "delay": timingValue(cat.testDelay, 30), "interval": timingValue(cat.testInterval, 30), "maxtime": timingValue(cat.testMax, 8),
		"call": wire.Object{httpx.LegacyProbeTestKey: wire.EmptyObj(), "scriptTest": wire.EmptyObj()}, "result": wire.Object{httpx.LegacyProbeTestKey: wire.EmptyObj(), "scriptTest": wire.EmptyObj()},
		"testSummary": wire.EmptyObj(), "successPercentage": 0,
	}
	return start, test, nil
}

func mergePreparedCheck(raw any, latest wire.Object) wire.Object {
	if wire.Str(raw) == "" {
		return latest
	}
	old, err := wire.DecodeDoc(wire.Str(raw))
	if err != nil {
		return latest
	}
	for _, field := range []string{"config", "delay", "interval", "timeout", "maxtime"} {
		if value, ok := latest[field]; ok {
			old[field] = value
		} else {
			delete(old, field)
		}
	}
	for _, field := range []string{"call", "result", "testSummary", "startSummary", "successPercentage"} {
		if value, ok := latest[field]; ok && old[field] == nil {
			old[field] = value
		}
	}
	return old
}
