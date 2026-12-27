package observe

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// A full definition can be sent back by older clients. Server-managed fields
// are not editable. A caller may supply the ID when recreating a deleted rule.
func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(CheckDefinition{}, schemas)
	openapi.ReflectSchema(ObserveCheckRunRequest{}, schemas)
	def := schemas["CheckDefinition"].(map[string]any)
	cfg := schemas["CheckConfig"].(map[string]any)
	def["additionalProperties"] = false
	cfg["additionalProperties"] = false
	fields := def["properties"].(map[string]any)
	for _, name := range []string{"projectId", "consecutiveFailures", "lastVerdict", "lastRunAt", "createdBy", "createdAt", "updatedBy", "updatedAt"} {
		fields[name].(map[string]any)["readOnly"] = true
	}
	for field, value := range map[string]any{
		"scopeType": ScopePeriodic, "status": CheckStatusActive, "attempts": 1,
		"timeoutSeconds": 10, "passThresholdPercent": 100, "alertAfterFailures": 3,
	} {
		fields[field].(map[string]any)["default"] = value
	}
	config := cfg["properties"].(map[string]any)
	for field, value := range map[string]any{"method": http.MethodGet, "minInstances": 1, "expectExitCode": 0} {
		config[field].(map[string]any)["default"] = value
	}
	const base = "/environments/{environment}/checks"
	const model = "CheckDefinition"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "observe_check_writes",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base:                    {RequestSchema: model, ResponseSchema: model, SuccessStatus: "201"},
			"PUT " + base + "/{checkId}":      {RequestSchema: model, ResponseSchema: model},
			"POST " + base + "/{checkId}/run": {RequestSchema: "ObserveCheckRunRequest", RequestBodyOptional: true},
		},
	})
}

// Keep the field list specific to definition writes. Other check endpoints
// retain their existing domain error response.
func writeCheckDefinitionErr(w http.ResponseWriter, err error) {
	var invalid *CheckValidationError
	if errors.As(err, &invalid) && invalid.fields.Any() {
		httpx.FailFields(w, invalid.fields.List())
		return
	}
	writeCheckErr(w, err)
}

// Check only the two management writes for unstoreable PostgreSQL text.
// Never include a header name, argument key or submitted value in errors.
func normalizeCheckWrite(def *CheckDefinition, allowPending bool) error {
	fields := normalizeCheckFields(def, allowPending)
	cfg := def.Config
	if def.CheckType == CheckTypeTCP && cfg.Host == "" && (cfg.Port < 0 || cfg.Port > 65535) {
		fields.Add("config.port", "TCP 端口须在 1 至 65535 之间")
	}
	text := func(path, value string) {
		if !strings.ContainsRune(value, 0) {
			return
		}
		for _, e := range fields.List() {
			if e.Field == path {
				return
			}
		}
		fields.Add(path, "不能包含空字符")
	}
	text("id", def.ID)
	text("name", def.Name)
	text("scopeId", def.ScopeID)
	text("stage", def.Stage)
	text("config.method", cfg.Method)
	text("config.url", cfg.URL)
	text("config.expectBodyContains", cfg.ExpectBodyContains)
	text("config.host", cfg.Host)
	text("config.processName", cfg.ProcessName)
	text("config.processPattern", cfg.ProcessPattern)
	text("config.scriptId", cfg.ScriptID)
	text("config.scriptName", cfg.ScriptName)
	text("config.scriptType", cfg.ScriptType)
	text("config.scriptDigest", cfg.ScriptDigest)
	text("config.executeUser", cfg.ExecuteUser)
	for i, host := range cfg.TargetHosts {
		if strings.ContainsRune(host, 0) {
			fields.Add(fmt.Sprintf("config.targetHosts[%d]", i), "主机名不能包含空字符")
		}
	}
	checkMap := func(path string, values map[string]string) {
		for k, v := range values {
			if strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) {
				fields.Add(path, "名称或值不能包含空字符")
				return
			}
		}
	}
	checkMap("config.headers", cfg.Headers)
	checkMap("config.scriptArgs", cfg.ScriptArgs)
	if !fields.Any() {
		return nil
	}
	return &CheckValidationError{Message: fields.List()[0].Message, fields: fields}
}
