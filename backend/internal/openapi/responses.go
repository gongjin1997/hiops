package openapi

import (
	"strings"

	"hiops/internal/httpx"
)

// JSON contracts come from the same reflector as request bodies. A binary
// response or stream must not inherit the default JSON schema.
func successResponse(spec httpx.RouteSpec, ov OperationOverride, reflector *Reflector, status string) map[string]any {
	if strings.HasPrefix(status, "3") {
		return map[string]any{"description": "浏览器跳转", "headers": map[string]any{"Location": map[string]any{"schema": map[string]any{"type": "string", "format": "uri-reference"}}}}
	}
	resp := map[string]any{"description": "成功"}
	if len(ov.ResponseHeaders) > 0 {
		resp["headers"] = ov.ResponseHeaders
	}
	if status == "204" {
		resp["description"] = "成功，无响应正文"
		return resp
	}
	types := ov.SuccessMediaTypes
	if spec.StreamSSE {
		types = []string{"text/event-stream"}
	}
	if len(types) == 0 {
		types = []string{"application/json"}
	}
	content := map[string]any{}
	for _, media := range types {
		var schema map[string]any
		switch media {
		case "application/json":
			switch {
			case ov.PassThrough:
				schema = map[string]any{"description": "上游 JSON 值或平台错误对象"}
			case len(ov.ResponseTypes) > 0:
				choices := make([]map[string]any, 0, len(ov.ResponseTypes))
				for _, v := range ov.ResponseTypes {
					choices = append(choices, reflector.Schema(v))
				}
				if len(choices) == 1 {
					schema = choices[0]
				} else {
					schema = map[string]any{"anyOf": choices}
				}
			case ov.ResponseSchema != "":
				schema = map[string]any{"$ref": "#/components/schemas/" + ov.ResponseSchema}
			case spec.Response != nil:
				schema = reflector.Schema(spec.Response)
			}
			if len(schema) == 0 {
				schema = map[string]any{"type": "object", "description": "本操作只声明 JSON 对象，未逐项约束其属性。"}
			}
		case "text/event-stream", "text/plain":
			schema = map[string]any{"type": "string"}
		default:
			schema = map[string]any{"type": "string", "format": "binary"}
		}
		content[media] = map[string]any{"schema": schema}
	}
	resp["content"] = content
	return resp
}

// StringParameter is for literal query/header arguments, not path variables.
func StringParameter(in, name, description string, required bool) map[string]any {
	return map[string]any{"name": name, "in": in, "description": description, "required": required, "schema": map[string]any{"type": "string"}}
}

// RequestKey documents a key enforced by the handler independently of
// RouteSpec.Idempotent. Do not enable middleware for these handlers.
func RequestKey(required bool) map[string]any {
	p := StringParameter("header", httpx.IdempotencyKeyHeader, "同一次操作重试时保持键和请求内容一致", required)
	p["schema"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	return p
}

// CandidateParameters 与 httpx.ReadCandidateParams 共用分页范围。
func CandidateParameters(search string, defaultLimit int) []map[string]any {
	return []map[string]any{
		StringParameter("query", "q", search, false),
		{"name": "limit", "in": "query", "required": false, "description": "单页条数",
			"schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": defaultLimit}},
		StringParameter("query", "cursor", "相同身份和查询条件下上一页返回的游标", false),
	}
}
