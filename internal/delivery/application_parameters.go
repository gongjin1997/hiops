package delivery

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const appParametersPath = httpx.LegacyPrefix + "/model/api/deploy/parameter/appid/last"

func (s service) registerApplicationParameters(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(m, wrap, "GET", appParametersPath, func(w http.ResponseWriter, r *http.Request) {
		writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) { return s.applicationParameters(tx, r, opts) })
	})
}

func (s service) applicationParameters(tx *sql.Tx, r *http.Request, opts Options) (result, error) {
	q := r.URL.Query()
	return collectApplicationParameters(r.Context(), tx, q.Get("appid"), q.Get("key"), opts, r.Header.Get("X-HiOPS-Role") == "admin")
}

func collectApplicationParameters(ctx context.Context, tx *sql.Tx, app, key string, opts Options, reveal bool) (result, error) {
	if strings.TrimSpace(app) == "" {
		return bad("appid不能为空"), nil
	}
	rows, err := readApplicationParameterRows(ctx, tx, app, key)
	if err != nil {
		return result{}, err
	}
	for i, row := range rows {
		kind := str(row["parameterType"])
		if tag, fromParameterTable := row["encryptTag"]; fromParameterTable {
			value, problem := visibleParameterValue(str(row["keyValue"]), str(tag), parameterCipherScope(kind, row), opts.CredentialKey, reveal)
			if problem != "" {
				return bad(problem), nil
			}
			row["keyValue"] = value
		}
		if kind == "global" {
			rows[i] = object{"parameterType": kind, "appid": app, "keyName": row["keyName"], "keyValue": row["keyValue"], "description": row["description"]}
		}
	}
	return success(rows), nil
}

// ReadTemplateApplicationValues reads the execution-time AppDeploy parameters
// for the authorized application, preserving the merge order for step keys.
func ReadTemplateApplicationValues(ctx context.Context, tx *sql.Tx, app, credential string) ([]NamedTemplateValue, error) {
	if strings.TrimSpace(app) == "" {
		return nil, errors.New("appid不能为空")
	}
	rows, err := readApplicationParameterRows(ctx, tx, app, "")
	if err != nil {
		return nil, err
	}
	values := make([]NamedTemplateValue, 0, len(rows))
	for _, row := range rows {
		value, err := visibleTemplateValue(row, parameterCipherScope(str(row["parameterType"]), row), credential)
		if err != nil {
			return nil, err
		}
		values = append(values, NamedTemplateValue{Name: str(row["keyName"]), TemplateValue: value})
	}
	return values, nil
}

// A lower-priority source cannot displace an earlier value with the same name.
func readApplicationParameterRows(ctx context.Context, tx *sql.Tx, app, key string) ([]object, error) {
	seen := map[string]bool{}
	out := []object{}
	add := func(row object) {
		name := str(row["keyName"])
		if !seen[name] {
			seen[name] = true
			out = append(out, row)
		}
	}
	specs, err := specificationRows(ctx, tx, " WHERE app_id=$1 ORDER BY parameter_name,id", app)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		for _, row := range spec.parameters() {
			name := str(row["specParameterName"])
			if key == "" || strings.EqualFold(name, key) {
				add(object{"parameterType": "service", "appid": app, "keyName": name, "keyValue": row["specParameterValue"]})
			}
		}
	}
	services, err := prepRows(ctx, tx, parameterFields, parameterTable, ` WHERE parameter_type='service' AND version_tag='last' AND appid=$1 AND ($2='' OR key_name=$2) ORDER BY last_updated_time DESC,id`, app, key)
	if err != nil {
		return nil, err
	}
	for _, row := range services {
		add(row)
	}
	global, err := prepRows(ctx, tx, parameterFields, parameterTable, ` WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND ($2='' OR lower(key_name)=lower($2)) ORDER BY key_name,id`, app, key)
	if err != nil {
		return nil, err
	}
	for _, row := range global {
		add(row)
	}
	return out, nil
}

func parameterValueSensitive(value, tag string) bool {
	return tag == "1" || tag == "true" || strings.HasPrefix(value, protectedGlobalPrefix)
}

func visibleParameterValue(value, tag, scope, credential string, reveal bool) (string, string) {
	if !parameterValueSensitive(value, tag) {
		return value, ""
	}
	if !reveal {
		return maskedStorageKey, ""
	}
	if !strings.HasPrefix(value, protectedGlobalPrefix) {
		return "", "历史加密参数需先迁入本地密钥"
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, protectedGlobalPrefix))
	if err != nil {
		return "", "参数密文格式无效"
	}
	plain, err := objectstore.OpenCredential(credential, scope, raw)
	if err != nil {
		return "", "无法读取加密参数"
	}
	return plain, ""
}
