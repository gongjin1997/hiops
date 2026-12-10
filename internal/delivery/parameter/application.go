package parameter

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const appParametersPath = httpx.LegacyPrefix + "/model/api/deploy/parameter/appid/last"
const AppParametersPath = appParametersPath

func RegisterApplicationParameters(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.MountExact(m, wrap, "GET", appParametersPath, func(w http.ResponseWriter, r *http.Request) {
		preparation.WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) { return s.applicationParameters(tx, r, opts) })
	})
}

func (s service) applicationParameters(tx *sql.Tx, r *http.Request, opts wire.Options) (wire.Result, error) {
	q := r.URL.Query()
	return collectApplicationParameters(r.Context(), tx, q.Get("appid"), q.Get("key"), opts, r.Header.Get("X-HiOPS-Role") == "admin")
}

func collectApplicationParameters(ctx context.Context, tx *sql.Tx, app, key string, opts wire.Options, reveal bool) (wire.Result, error) {
	if strings.TrimSpace(app) == "" {
		return wire.Bad("appid不能为空"), nil
	}
	rows, err := readApplicationParameterRows(ctx, tx, app, key)
	if err != nil {
		return wire.Result{}, err
	}
	for i, row := range rows {
		kind := wire.Str(row["parameterType"])
		if tag, fromParameterTable := row["encryptTag"]; fromParameterTable {
			value, problem := wire.VisibleParameterValue(wire.Str(row["keyValue"]), wire.Str(tag), parameterCipherScope(kind, row), opts.CredentialKey, reveal)
			if problem != "" {
				return wire.Bad(problem), nil
			}
			row["keyValue"] = value
		}
		if kind == "global" {
			rows[i] = wire.Object{"parameterType": kind, "appid": app, "keyName": row["keyName"], "keyValue": row["keyValue"], "description": row["description"]}
		}
	}
	return wire.Success(rows), nil
}

// ReadTemplateApplicationValues reads the execution-time AppDeploy parameters
// for the authorized application, preserving the merge order for step keys.
func ReadTemplateApplicationValues(ctx context.Context, tx *sql.Tx, app, credential string) ([]wire.NamedTemplateValue, error) {
	if strings.TrimSpace(app) == "" {
		return nil, errors.New("appid不能为空")
	}
	rows, err := readApplicationParameterRows(ctx, tx, app, "")
	if err != nil {
		return nil, err
	}
	values := make([]wire.NamedTemplateValue, 0, len(rows))
	for _, row := range rows {
		value, err := visibleTemplateValue(row, parameterCipherScope(wire.Str(row["parameterType"]), row), credential)
		if err != nil {
			return nil, err
		}
		values = append(values, wire.NamedTemplateValue{Name: wire.Str(row["keyName"]), TemplateValue: value})
	}
	return values, nil
}

// A lower-priority source cannot displace an earlier value with the same name.
func readApplicationParameterRows(ctx context.Context, tx *sql.Tx, app, key string) ([]wire.Object, error) {
	seen := map[string]bool{}
	out := []wire.Object{}
	add := func(row wire.Object) {
		name := wire.Str(row["keyName"])
		if !seen[name] {
			seen[name] = true
			out = append(out, row)
		}
	}
	specs, err := specification.Rows(ctx, tx, " WHERE app_id=$1 ORDER BY parameter_name,id", app)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		for _, row := range spec.Parameters() {
			name := wire.Str(row["specParameterName"])
			if key == "" || strings.EqualFold(name, key) {
				add(wire.Object{"parameterType": "service", "appid": app, "keyName": name, "keyValue": row["specParameterValue"]})
			}
		}
	}
	services, err := preparation.Rows(ctx, tx, parameterFields, parameterTable, ` WHERE parameter_type='service' AND version_tag='last' AND appid=$1 AND ($2='' OR key_name=$2) ORDER BY last_updated_time DESC,id`, app, key)
	if err != nil {
		return nil, err
	}
	for _, row := range services {
		add(row)
	}
	global, err := preparation.Rows(ctx, tx, parameterFields, parameterTable, ` WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND ($2='' OR lower(key_name)=lower($2)) ORDER BY key_name,id`, app, key)
	if err != nil {
		return nil, err
	}
	for _, row := range global {
		add(row)
	}
	return out, nil
}
