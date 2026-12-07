package legacyconfig

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"liveops/internal/legacymodel"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func readBody(r *http.Request) (map[string]any, *response) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, new(unreadableBody())
	}
	v, errorMessage := legacymodel.ParseJSON(string(data), '{')
	if errorMessage != "" {
		return nil, new(jsonFailure(errorMessage))
	}
	body, ok := v.(map[string]any)
	if !ok {
		return nil, new(unreadableBody())
	}
	return body, nil
}

func matchBodyFields(body map[string]any, fields ...string) map[string]any {
	matched := make(map[string]any, len(fields))
	for _, field := range fields {
		if v, exact := body[field]; exact {
			matched[field] = v
			continue
		}
		for name, v := range body {
			name = strings.ReplaceAll(strings.ReplaceAll(name, "_", ""), "-", "")
			if strings.EqualFold(name, field) {
				matched[field] = v
				break
			}
		}
	}
	return matched
}

func configBody(r *http.Request) (configRecord, *response) {
	raw, problem := readBody(r)
	if problem != nil {
		return configRecord{}, problem
	}
	body := matchBodyFields(raw, "id", "name", "code", "description", "type", "config", "version", "all", "createdTime", "lastUpdatedTime")
	cfg := configRecord{
		id: jsonString(body["id"]), name: jsonString(body["name"]), code: jsonString(body["code"]),
		description: jsonString(body["description"]), configType: jsonString(body["type"]),
		config: jsonString(body["config"]), version: jsonString(body["version"]),
	}
	all, err := bodyBool(body["all"])
	if err != nil {
		return cfg, new(jsonFailure("parseBoolean error, field : all"))
	}
	if problem := bodyDates(body); problem != nil {
		return cfg, problem
	}
	switch {
	case value(cfg.name) == "":
		return cfg, new(legacyError("配置名称不能为空"))
	case value(cfg.code) == "":
		return cfg, new(legacyError("配置编码不能为空"))
	case javaStringLength(value(cfg.description)) > 256:
		return cfg, new(legacyError("配置描述长度不能大于256"))
	case value(cfg.configType) == "":
		return cfg, new(legacyError("type不能为空"))
	case value(cfg.config) == "":
		return cfg, new(legacyError("应用服务配置不能为空"))
	case all == nil:
		return cfg, new(legacyError("是否全局配置不能为空"))
	case *all:
		cfg.appid = new("All")
	default:
		appid, problem := appID(r)
		cfg.appid = &appid
		return cfg, problem
	}
	return cfg, nil
}

func envBody(r *http.Request) (envRecord, *response) {
	raw, problem := readBody(r)
	if problem != nil {
		return envRecord{}, problem
	}
	body := matchBodyFields(raw, "id", "name", "code", "description", "configList", "isPushed", "version", "createdTime", "lastUpdatedTime")
	config := body["configList"]
	var ids []string
	switch list := config.(type) {
	case nil:
	case []any:
		for _, id := range list {
			ids = append(ids, value(jsonString(id)))
		}
	default:
		if id := jsonString(list); value(id) != "" {
			ids = append(ids, *id)
		}
	}
	env := envRecord{
		id: jsonString(body["id"]), name: jsonString(body["name"]), code: jsonString(body["code"]),
		description: jsonString(body["description"]), configList: joinConfigIDs(ids),
	}
	for _, field := range []string{"isPushed", "version"} {
		if !validBodyInteger(body[field]) {
			return env, new(jsonFailure("parseInt error, field : " + field))
		}
	}
	if problem := bodyDates(body); problem != nil {
		return env, problem
	}
	switch {
	case value(env.name) == "":
		return env, new(legacyError("环境名称不能为空"))
	case value(env.code) == "":
		return env, new(legacyError("环境编码不能为空"))
	case javaStringLength(value(env.description)) > 256:
		return env, new(legacyError("环境描述长度不能大于256"))
	}
	return env, nil
}

func bodyBool(v any) (*bool, error) {
	switch v := v.(type) {
	case nil:
		return nil, nil
	case bool:
		return &v, nil
	case json.Number:
		n, err := v.Float64()
		return new(int64(n) == 1), err
	case string:
		switch strings.ToLower(v) {
		case "true", "1":
			return new(true), nil
		case "false", "0":
			return new(false), nil
		case "", "null":
			return nil, nil
		}
	}
	return nil, fmt.Errorf("invalid boolean")
}

func validBodyInteger(v any) bool {
	switch v := v.(type) {
	case nil, bool, json.Number:
		return true
	case string:
		if v == "" || v == "null" || v == "NULL" {
			return true
		}
		_, err := strconv.ParseInt(strings.ReplaceAll(v, ",", ""), 10, 32)
		return err == nil
	}
	return false
}

func bodyDates(body map[string]any) *response {
	for _, field := range []string{"createdTime", "lastUpdatedTime"} {
		v := body[field]
		switch v := v.(type) {
		case nil, json.Number:
		case string:
			if v == "" || strings.EqualFold(v, "null") {
				continue
			}
			if _, err := strconv.ParseInt(v, 10, 64); err == nil {
				continue
			}
			parsed := false
			for _, layout := range []string{dateFormat, "2006-01-02", time.RFC3339Nano, "2006-01-02 15:04:05.999", "2006/01/02"} {
				if _, err := time.Parse(layout, v); err == nil {
					parsed = true
					break
				}
			}
			if !parsed {
				return new(jsonFailure(fmt.Sprintf("For input string: %q", v)))
			}
		default:
			return new(jsonFailure("parse error"))
		}
	}
	return nil
}

func javaStringLength(s string) int {
	length := 0
	for _, c := range s {
		length++
		if c > 0xFFFF {
			length++
		}
	}
	return length
}

func javaWhitespace(c rune) bool {
	if c == '\u00a0' || c == '\u2007' || c == '\u202f' {
		return false
	}
	return unicode.Is(unicode.Z, c) || c >= '\t' && c <= '\r' || c >= 0x1C && c <= 0x1F
}

var historyQueryFields = []string{"createdTime", "lastUpdatedTime"}
var configQueryFields = []string{"all", "createdTime", "lastUpdatedTime"}
var envQueryFields = []string{"isPushed", "version", "createdTime", "lastUpdatedTime"}

func validateQuery(q url.Values, fields []string) *response {
	for _, field := range fields {
		v := queryScalar(q, field)
		if v == nil {
			continue
		}
		switch field {
		case "all":
			switch strings.ToLower(strings.TrimSpace(*v)) {
			case "", "true", "on", "yes", "1", "false", "off", "no", "0":
				continue
			}
			return new(bindError(q, field, "java.lang.Boolean", fmt.Sprintf("java.lang.IllegalArgumentException: Invalid boolean value [%s]", strings.TrimSpace(*v))))
		case "isPushed", "version":
			if _, err := queryInteger(q, field); err != nil {
				clean := strings.Map(func(c rune) rune {
					if javaWhitespace(c) {
						return -1
					}
					return c
				}, *v)
				return new(bindError(q, field, "java.lang.Integer", fmt.Sprintf("java.lang.NumberFormatException: For input string: %q", clean)))
			}
		default:
			if _, err := time.Parse("1/2/06", *v); err != nil {
				msg := fmt.Sprintf("org.springframework.core.convert.ConversionFailedException: Failed to convert from type [java.lang.String] to type [@com.alibaba.fastjson.annotation.JSONField java.util.Date] for value [%s]; nested exception is java.lang.IllegalArgumentException", *v)
				return new(bindError(q, field, "java.util.Date", msg))
			}
		}
	}
	return nil
}

func bindError(q url.Values, field, target, exception string) response {
	source := "java.lang.String"
	if len(queryValues(q, field)) > 1 {
		source += "[]"
	}
	return response{Code: "201", Message: fmt.Sprintf("Failed to convert property value of type '%s' to required type '%s' for property '%s'; nested exception is %s", source, target, field, exception)}
}

func queryAudit(q url.Values) auditColumns {
	return auditColumns{createdBy: queryString(q, "createdBy"), lastUpdatedBy: queryString(q, "lastUpdatedBy")}
}

func queryValues(q url.Values, name string) []string {
	if vs, present := q[name]; present {
		return vs
	}
	return q[name+"[]"]
}

func queryString(q url.Values, name string) *string {
	vs := queryValues(q, name)
	if len(vs) == 0 {
		return nil
	}
	return new(strings.Join(vs, ","))
}

func queryScalar(q url.Values, name string) *string {
	vs := queryValues(q, name)
	if len(vs) == 0 {
		return nil
	}
	return &vs[0]
}

func queryInteger(q url.Values, name string) (*int32, error) {
	v := queryScalar(q, name)
	if v == nil || *v == "" {
		return nil, nil
	}
	clean := strings.Map(func(c rune) rune {
		if javaWhitespace(c) {
			return -1
		}
		return c
	}, *v)
	abs := strings.TrimLeft(clean, "-+")
	base := 10
	if strings.HasPrefix(abs, "0x") || strings.HasPrefix(abs, "0X") || strings.HasPrefix(abs, "#") {
		base = 16
		first := len(clean) - len(abs)
		skip := 2
		if abs[0] == '#' {
			skip = 1
		}
		clean = clean[:first] + abs[skip:]
	}
	n, err := strconv.ParseInt(clean, base, 32)
	if err != nil {
		return nil, err
	}
	return new(int32(n)), nil
}

func queryStringList(q url.Values, field string) []string {
	vs := queryValues(q, field)
	if len(vs) == 1 {
		parts := strings.Split(vs[0], ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		vs = parts
	}
	if len(vs) > 0 {
		return vs
	}
	var out []string
	prefix := field + "["
	for key, inputs := range q {
		if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, "]") || len(inputs) == 0 {
			continue
		}
		index, err := strconv.Atoi(key[len(prefix) : len(key)-1])
		if err != nil || index < 0 || index >= 256 {
			continue
		}
		for len(out) <= index {
			out = append(out, "")
		}
		out[index] = strings.Join(inputs, ",")
	}
	return out
}

func joinConfigIDs(ids []string) *string {
	if len(ids) == 0 {
		return nil
	}
	return new(strings.Join(ids, ","))
}

func splitConfigIDs(config *string) []string {
	if value(config) == "" {
		return []string{}
	}
	ids := strings.Split(*config, ",")
	end := len(ids)
	for end > 0 && ids[end-1] == "" {
		end--
	}
	return ids[:end]
}
