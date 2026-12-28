package openapi

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hiops/internal/httpx"
)

var (
	timeType       = reflect.TypeOf(time.Time{})
	rawMessageType = reflect.TypeOf(json.RawMessage{})
)

// ReflectSchema converts a Go zero-value into an OpenAPI 3.1 JSON Schema object,
// registering named struct types under schemas and returning a $ref when named (P5-24 G01).
func ReflectSchema(val any, schemas map[string]any) map[string]any {
	if val == nil {
		return nil
	}
	if schemas == nil {
		schemas = map[string]any{}
	}
	return reflectType(reflect.TypeOf(val), schemas, map[reflect.Type]string{})
}

// Reflector reflects many values into one schemas map and remembers the name
// it gave each Go type, so a type used by several routes gets one schema
// instead of a new package-prefixed copy per route (F-14).
type Reflector struct {
	schemas map[string]any
	seen    map[reflect.Type]string
}

// NewReflector starts a Reflector that registers named types under schemas.
func NewReflector(schemas map[string]any) *Reflector {
	if schemas == nil {
		schemas = map[string]any{}
	}
	return &Reflector{schemas: schemas, seen: map[reflect.Type]string{}}
}

// Schema converts one Go zero-value, as ReflectSchema does.
func (r *Reflector) Schema(val any) map[string]any {
	if val == nil {
		return nil
	}
	return reflectType(reflect.TypeOf(val), r.schemas, r.seen)
}

func schemaNameForType(t reflect.Type, schemas map[string]any, seen map[reflect.Type]string) string {
	if name, ok := seen[t]; ok {
		return name
	}
	base := t.Name()
	if base == "" {
		return ""
	}
	// If the short type name is already taken by another Go type or hand-written schema,
	// prefix with the PascalCased package name for determinism.
	if _, exists := schemas[base]; exists {
		pkg := path.Base(t.PkgPath())
		if pkg != "" && pkg != "." && pkg != "/" {
			pkgTitle := strings.ToUpper(pkg[:1]) + pkg[1:]
			candidate := pkgTitle + base
			if _, exists2 := schemas[candidate]; !exists2 {
				return candidate
			}
		}
	}
	return base
}

func reflectType(t reflect.Type, schemas map[string]any, seen map[reflect.Type]string) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == rawMessageType {
		return map[string]any{"type": "object", "additionalProperties": true}
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{
			"type":  "array",
			"items": reflectType(t.Elem(), schemas, seen),
		}
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			if t.Elem().Kind() == reflect.Interface || t.Elem() == rawMessageType {
				return map[string]any{"type": "object", "additionalProperties": true}
			}
			valSchema := reflectType(t.Elem(), schemas, seen)
			if valSchema == nil || len(valSchema) == 0 {
				return map[string]any{"type": "object", "additionalProperties": true}
			}
			return map[string]any{"type": "object", "additionalProperties": valSchema}
		}
		return map[string]any{"type": "object", "additionalProperties": true}
	case reflect.Interface:
		return map[string]any{"type": "object", "additionalProperties": true}
	case reflect.Struct:
		if name, ok := seen[t]; ok {
			return map[string]any{"$ref": "#/components/schemas/" + name}
		}
		name := schemaNameForType(t, schemas, seen)
		if name != "" {
			seen[t] = name
		}
		props := map[string]any{}
		var required, present []string
		collectStructFields(t, props, &required, &present, schemas, seen)
		obj := map[string]any{
			"type":       "object",
			"properties": props,
		}
		if len(required) > 0 {
			obj["required"] = required
		}
		// F-14: fields without omitempty are always in the JSON this type
		// encodes to. The TypeScript generator makes them required where the
		// type is only ever a response.
		if len(present) > 0 {
			obj[PresentFieldsKey] = present
		}
		if name != "" {
			schemas[name] = obj
			return map[string]any{"$ref": "#/components/schemas/" + name}
		}
		return obj
	default:
		return map[string]any{"type": "object"}
	}
}

// PresentFieldsKey lists, in a reflected struct schema, the properties
// encoding/json always writes (no omitempty).
const PresentFieldsKey = "x-hiops-present"

func collectStructFields(t reflect.Type, props map[string]any, required, present *[]string, schemas map[string]any, seen map[reflect.Type]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		jsonTag := f.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		jsonName, opts := parseJSONTag(jsonTag)
		if f.Anonymous && jsonName == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != timeType {
				collectStructFields(ft, props, required, present, schemas, seen)
				continue
			}
		}
		// encoding/json promotes exported fields of unexported embedded structs.
		if !f.IsExported() {
			continue
		}
		if jsonName == "" {
			jsonName = f.Name
		}

		propSchema := reflectType(f.Type, schemas, seen)
		propCopy := make(map[string]any, len(propSchema)+6)
		for k, v := range propSchema {
			propCopy[k] = v
		}
		// The ",string" option writes a number or bool as a JSON string.
		if opts["string"] {
			if kind, _ := propCopy["type"].(string); kind == "integer" || kind == "number" || kind == "boolean" {
				propCopy["type"] = "string"
				delete(propCopy, "format")
			}
		}
		applyFieldTags(f, propCopy, jsonName, opts, required)
		props[jsonName] = propCopy
		// A nil pointer, slice or map encodes as null, so only other kinds
		// count as always present, unless the field says the code always
		// fills it (present:"true").
		switch f.Type.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
			if f.Tag.Get("present") == "true" && !opts["omitempty"] {
				*present = append(*present, jsonName)
			}
		default:
			if !opts["omitempty"] && !opts["omitzero"] {
				*present = append(*present, jsonName)
			}
		}
	}
}

func parseJSONTag(tag string) (string, map[string]bool) {
	opts := map[string]bool{}
	if tag == "" {
		return "", opts
	}
	parts := strings.Split(tag, ",")
	for _, p := range parts[1:] {
		if p != "" {
			opts[p] = true
		}
	}
	return parts[0], opts
}

func applyFieldTags(f reflect.StructField, prop map[string]any, jsonName string, jsonOpts map[string]bool, required *[]string) {
	if label := strings.TrimSpace(f.Tag.Get("label")); label != "" {
		prop["title"] = label
	}
	if f.Tag.Get("format") == "binary" && prop["type"] == "string" {
		prop["format"] = "binary"
	}
	if desc := strings.TrimSpace(f.Tag.Get("desc")); desc != "" {
		prop["description"] = desc
	}
	if req := strings.TrimSpace(f.Tag.Get("required")); req == "true" {
		*required = append(*required, jsonName)
	}
	if raw := strings.TrimSpace(f.Tag.Get("minLength")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			prop["minLength"] = n
		}
	}
	if raw := strings.TrimSpace(f.Tag.Get("maxLength")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			prop["maxLength"] = n
		}
	}
	if raw := strings.TrimSpace(f.Tag.Get("minimum")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			prop["minimum"] = n
		}
	}
	if raw := strings.TrimSpace(f.Tag.Get("maximum")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			prop["maximum"] = n
		}
	}
	if pat := strings.TrimSpace(f.Tag.Get("pattern")); pat != "" {
		prop["pattern"] = pat
	}
	if rawEnum := strings.TrimSpace(f.Tag.Get("enum")); rawEnum != "" {
		parts := strings.Split(rawEnum, ",")
		vals := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				vals = append(vals, s)
			}
		}
		if len(vals) > 0 {
			prop["enum"] = vals
		}
	}
	if f.Tag.Get("readOnly") == "true" {
		prop["readOnly"] = true
	}
	if f.Tag.Get("nullable") == "true" {
		value := map[string]any{}
		for k, v := range prop {
			value[k] = v
			delete(prop, k)
		}
		prop["oneOf"] = []any{value, map[string]any{"type": "null"}}
	}
	if strings.TrimSpace(f.Tag.Get("writeOnly")) == "true" {
		prop["writeOnly"] = true
	}
	_ = jsonOpts
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// DELETE participates only when a body has been explicitly declared.
// Query parameters, a response type and idempotency are not declarations.
func usesRequestBody(method string, declared bool) bool {
	switch method {
	case "post", "put", "patch":
		return true
	case "delete":
		return declared
	}
	return false
}

func requestMedia(spec httpx.RouteSpec) string {
	if spec.RequestMediaType != "" {
		return spec.RequestMediaType
	}
	return "application/json"
}

// ValidateAPIContracts applies the write rules to every registered operation
// and requires a human-readable Chinese summary on reads and bodyless deletes.
func ValidateAPIContracts(specs []httpx.RouteSpec, doc Document) []string {
	problems := ValidateDomainWriteContracts(specs, doc, nil)
	for _, spec := range specs {
		method := strings.ToLower(spec.Method)
		op, _ := doc.Paths[spec.Pattern][method].(map[string]any)
		if _, hasBody := op["requestBody"]; usesRequestBody(method, spec.Request != nil || doc.deleteBodyOverrides[spec.Pattern] || hasBody) {
			continue
		}
		summary, _ := op["summary"].(string)
		if !containsHan(summary) {
			problems = append(problems, fmt.Sprintf("%s %s 缺少中文摘要", spec.Method, spec.Pattern))
		}
	}
	return problems
}

// ValidateDomainWriteContracts checks POST/PUT/PATCH and body-bearing DELETE
// routes for a Chinese summary, a schema reference or object properties,
// and a non-empty title on every request field, including nested fields.
func ValidateDomainWriteContracts(specs []httpx.RouteSpec, doc Document, match func(httpx.RouteSpec) bool) []string {
	var problems []string
	for _, spec := range specs {
		if match != nil && !match(spec) {
			continue
		}
		method := strings.ToUpper(strings.TrimSpace(spec.Method))
		pathItem, found := doc.Paths[spec.Pattern]
		lower := strings.ToLower(method)
		op, ok := pathItem[lower].(map[string]any)
		// A document read from /openapi.json carries overrides in the
		// operation itself, without Build's local declaration metadata.
		_, hasBody := op["requestBody"]
		if !usesRequestBody(lower, spec.Request != nil || doc.deleteBodyOverrides[spec.Pattern] || hasBody) {
			continue
		}
		if !found {
			problems = append(problems, fmt.Sprintf("%s %s 未出现在 OpenAPI paths 中", method, spec.Pattern))
			continue
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("%s %s 操作缺失", method, spec.Pattern))
			continue
		}
		summary, _ := op["summary"].(string)
		if strings.TrimSpace(summary) == "" || summary == method+" "+spec.Pattern || !containsHan(summary) {
			problems = append(problems, fmt.Sprintf("%s %s 缺少中文摘要 summary（当前：%q）", method, spec.Pattern, summary))
		}
		if spec.NoRequestBody {
			if spec.Request != nil || spec.RequestOptional || spec.RequestMediaType != "" || len(spec.AdditionalMediaTypes) != 0 || hasBody {
				problems = append(problems, fmt.Sprintf("%s %s 无正文声明与请求结构冲突", method, spec.Pattern))
			}
			continue
		}
		rb, _ := op["requestBody"].(map[string]any)
		content, _ := rb["content"].(map[string]any)
		media, _ := content[requestMedia(spec)].(map[string]any)
		reqSchema, _ := media["schema"].(map[string]any)
		if len(reqSchema) == 0 {
			problems = append(problems, fmt.Sprintf("%s %s 缺少请求体结构 schema", method, spec.Pattern))
			continue
		}
		resolved := ResolveSchemaRef(reqSchema, doc.Components.Schemas)
		props, _ := resolved["properties"].(map[string]any)
		if spec.RequestMediaType == "application/octet-stream" && resolved["type"] == "string" && resolved["format"] == "binary" {
			continue
		}
		if _, missing := resolved["$ref"]; missing || (len(props) == 0 && !dynamicRequest(resolved)) {
			problems = append(problems, fmt.Sprintf("%s %s 未声明请求结构（Request 结构体）", method, spec.Pattern))
			continue
		}
		visited := map[string]bool{}
		validateSchemaPropertyTitles(method+" "+spec.Pattern, "", reqSchema, doc.Components.Schemas, visited, &problems)
	}
	return problems
}

// Dynamic inputs are real maps (additionalProperties) or JSON alternatives
// (oneOf). A closed empty object and an empty union describe neither.
func dynamicRequest(schema map[string]any) bool {
	switch extra := schema["additionalProperties"].(type) {
	case bool:
		if extra {
			return true
		}
	case map[string]any:
		if len(extra) != 0 {
			return true
		}
	}
	return len(schemaChoices(schema)) != 0
}

func schemaChoices(schema map[string]any) []map[string]any {
	switch choices := schema["oneOf"].(type) {
	case []map[string]any:
		return choices
	case []any: // decoded /openapi.json
		var result []map[string]any
		for _, choice := range choices {
			if option, ok := choice.(map[string]any); ok {
				result = append(result, option)
			}
		}
		return result
	}
	return nil
}

// ResolveSchemaRef 返回当前定义指向的结构，内联结构直接返回。
func ResolveSchemaRef(schema map[string]any, schemas map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	if ref, ok := schema["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		if strings.HasPrefix(ref, prefix) {
			if target, ok := schemas[strings.TrimPrefix(ref, prefix)].(map[string]any); ok {
				return target
			}
		}
	}
	return schema
}

func validateSchemaPropertyTitles(route, prefix string, schema map[string]any, schemas map[string]any, visited map[string]bool, problems *[]string) {
	if schema == nil {
		return
	}
	if ref, ok := schema["$ref"].(string); ok {
		if visited[ref] {
			return
		}
		visited[ref] = true
		schema = ResolveSchemaRef(schema, schemas)
		if _, missing := schema["$ref"]; missing {
			*problems = append(*problems, fmt.Sprintf("%s 字段 %s 缺少引用的结构 %s", route, prefix, ref))
			return
		}
	}
	if extra, ok := schema["additionalProperties"].(map[string]any); ok {
		validateSchemaPropertyTitles(route, prefix+"{}", extra, schemas, visited, problems)
	}
	for _, option := range schemaChoices(schema) {
		validateSchemaPropertyTitles(route, prefix, option, schemas, visited, problems)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		validateSchemaPropertyTitles(route, prefix+"[]", items, schemas, visited, problems)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return
	}
	for name, rawProp := range props {
		propMap, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		fieldPath := name
		if prefix != "" {
			fieldPath = prefix + "." + name
		}
		title, _ := propMap["title"].(string)
		if !containsHan(title) {
			*problems = append(*problems, fmt.Sprintf("%s 字段 %s 缺少 title（请补充 label 标签）", route, fieldPath))
		}
		validateSchemaPropertyTitles(route, fieldPath, propMap, schemas, visited, problems)
	}
}
