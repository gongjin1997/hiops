package delivery

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
	"strings"
)

type preparedChecks struct {
	testType, script                        *string
	startDelay, startInterval, startTimeout *int64
	testDelay, testInterval, testMax        *int64
}

func serviceParameterInputs(ctx context.Context, tx *sql.Tx, index templateParameterIndex, mapping string) ([]object, error) {
	params, err := index.parameters(ctx, tx, mapping)
	if err != nil {
		return nil, err
	}
	inputs := make([]object, 0, len(params))
	for _, row := range params {
		inputs = append(inputs, object{"name": row["keyName"], "value": row["keyValue"], "appid": row["appid"], "mapping": row["mapping"]})
	}
	return inputs, nil
}

func deployInput(row serviceTemplate, inputs []object) object {
	mode := row.deployMode
	if mode == "" {
		if len(row.goRelease) > 0 {
			mode = "release"
		} else {
			mode = "template"
		}
	}
	x := object{"id": row.id, "appid": row.app, "deployType": row.kind, "deployMode": mode, "serviceConfig": inputs}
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

func attachCheckLabels(config object, label string) {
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

func configuredChecks(ctx context.Context, tx *sql.Tx, projectType *string, v serviceTemplate, catalog preparedChecks, inputs []object) (object, object, error) {
	level := "null"
	if v.level != nil {
		level = str(v.level)
	}
	labelPrefix := level + "." + v.name
	isDeploy := projectType != nil && strings.EqualFold(*projectType, "deploy")
	var startLabel, testLabel string
	var err error
	if isDeploy {
		startLabel, err = dictionaryLookup(ctx, tx, labelPrefix+".start.label")
		if err != nil {
			return nil, nil, err
		}
		testLabel, err = dictionaryLookup(ctx, tx, labelPrefix+".test.label")
		if err != nil {
			return nil, nil, err
		}
	}
	if startLabel == "" {
		startLabel, err = dictionaryLookup(ctx, tx, "schedule.start.label")
		if err != nil {
			return nil, nil, err
		}
		if startLabel == "" {
			startLabel = "核心,CORE"
		}
	}
	delay, interval, timeout := timingValue(catalog.startDelay, 30), timingValue(catalog.startInterval, 30), timingValue(catalog.startTimeout, 480)
	startConfig := object{"testType": httpx.LegacyProbeType, "appId": v.app, "reportName": v.service + "启动", "delay": delay, "interval": interval, "timeout": timeout}
	attachCheckLabels(startConfig, startLabel)
	start := object{"config": startConfig, "delay": delay, "interval": interval, "timeout": timeout, "call": emptyObj(), "result": emptyObj(), "startSummary": emptyObj()}
	probe, script := emptyObj(), emptyObj()
	testConfig := object{httpx.LegacyProbeTestConfigKey: "skip", "scriptTestConfig": "skip", httpx.LegacyProbeTestKey: probe, "scriptTest": script}
	if catalog.testType != nil {
		if strings.Contains(*catalog.testType, httpx.LegacyProbeType) {
			testConfig[httpx.LegacyProbeTestConfigKey] = "require"
			probe["testType"], probe["appId"], probe["reportName"] = httpx.LegacyProbeType, v.app, v.service+"测试"
			attachCheckLabels(probe, testLabel)
		}
		if strings.Contains(*catalog.testType, "SCRIPT") {
			testConfig["scriptTestConfig"] = "require"
			script["testType"], script["appId"], script["serviceConfig"] = "SCRIPT", v.app, inputs
			if catalog.script != nil {
				script["testScriptId"] = *catalog.script
			}
		}
	}
	test := object{
		"config": testConfig, "delay": timingValue(catalog.testDelay, 30), "interval": timingValue(catalog.testInterval, 30), "maxtime": timingValue(catalog.testMax, 8),
		"call": object{httpx.LegacyProbeTestKey: emptyObj(), "scriptTest": emptyObj()}, "result": object{httpx.LegacyProbeTestKey: emptyObj(), "scriptTest": emptyObj()},
		"testSummary": emptyObj(), "successPercentage": 0,
	}
	return start, test, nil
}

func mergePreparedCheck(raw any, latest object) object {
	if str(raw) == "" {
		return latest
	}
	old, err := decodeDoc(str(raw))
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
