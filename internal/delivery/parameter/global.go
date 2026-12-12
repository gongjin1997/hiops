package parameter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const GlobalParameterPath = httpx.LegacyPrefix + "/model/api/" + httpx.LegacyGlobalParamSegment + "/global/param"

// RestoreGlobalParameter writes one value using the same parsing, encryption,
// version pointer and audit behavior as the global-parameter API.
func RestoreGlobalParameter(tx *sql.Tx, r *http.Request, app, key, value string, description *string, encrypt *bool, opts wire.Options) (wire.Response, error) {
	in := wire.Object{"appid": app, "key": key, "value": value}
	if description != nil {
		in["description"] = *description
	}
	if encrypt != nil {
		in["encrypt"] = *encrypt
	}
	operation := r.Clone(r.Context())
	operation.Method = http.MethodPut
	return (service{}).writeGlobalParameter(tx, operation, in, opts)
}

// RevealExportValue opens ciphertext written by the Go global-parameter API.
func RevealExportValue(value, app, key, localKey string) string {
	clear, err := wire.VisibleParameterValue(value, "", app+"/"+key, localKey, true)
	if err != "" {
		return value
	}
	return clear
}

func RegisterGlobalParameters(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		wire.MountExact(mux, wrap, method, GlobalParameterPath, func(w http.ResponseWriter, r *http.Request) {
			in, err := wire.LegacyInputs(r)
			if err != nil {
				wire.Write(w, r, wire.Bad("请求体格式错误"))
				return
			}
			if method == http.MethodPut || method == http.MethodDelete {
				normApp, ok := ValidateAppScope(r.PathValue("project"), r.Header.Get("ops-appid"), wire.Str(in["appid"]))
				if !ok {
					httpx.FailField(w, "appid", "应用不属于本环境")
					return
				}
				in["appid"] = normApp
			}
			preparation.WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) {
				if method == "GET" {
					return s.readGlobalParameters(tx, r, in, opts)
				}
				return s.writeGlobalParameter(tx, r, in, opts)
			})
		})
	}
}

func (s service) readGlobalParameters(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options) (wire.Result, error) {
	appids := wire.Str(in["extAppids"])
	if strings.TrimSpace(appids) == "" {
		return wire.Bad("extAppids不能为空"), nil
	}
	reveal := false
	if flag := r.URL.Query().Get("decrypt"); flag != "" {
		parsed, err := strconv.ParseBool(flag)
		if err != nil {
			return wire.Bad("decrypt参数无效"), nil
		}
		reveal = parsed
	}
	// Match the environment data selected by the platform. The scope in this
	// filter names applications inside that environment, including the ALL view.
	const query = `SELECT key_name,coalesce(key_value,''),coalesce(appid,''),coalesce(description,''),coalesce(encrypt_tag,''),
 coalesce((extract(epoch from created_time)*1000)::bigint,version_time),coalesce((extract(epoch from last_updated_time)*1000)::bigint,version_time)
 FROM delivery_parameter_versions WHERE parameter_type='global' AND version_tag='last' AND ($1='' OR key_name=$1)
 AND ($2 OR appid=ANY($3)) ORDER BY appid,key_name,id`
	apps := strings.Split(appids, ",")
	for i := range apps {
		apps[i] = strings.TrimSpace(apps[i])
	}
	rows, err := tx.QueryContext(r.Context(), query, wire.Str(in["key"]), appids == "ALL", pq.Array(apps))
	if err != nil {
		return wire.Result{}, err
	}
	defer rows.Close()
	out := []wire.Object{}
	for rows.Next() {
		var k, value, app, desc, tag string
		var created, updated int64
		if err = rows.Scan(&k, &value, &app, &desc, &tag, &created, &updated); err != nil {
			return wire.Result{}, err
		}
		protected := tag == "1" || tag == "true" || strings.HasPrefix(value, wire.ProtectedGlobalPrefix)
		var problem string
		value, problem = wire.VisibleParameterValue(value, tag, app+"/"+k, opts.CredentialKey, reveal)
		if problem != "" {
			return wire.Bad(problem), nil
		}
		out = append(out, wire.Object{"key": k, "value": value, "appid": app, "description": desc, "createTime": created, "updateTime": updated, "encrypt": protected})
	}
	return wire.Success(out), rows.Err()
}

func (s service) writeGlobalParameter(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options) (wire.Result, error) {
	if normApp, ok := ValidateAppScope(r.PathValue("project"), r.Header.Get("ops-appid"), wire.Str(in["appid"])); !ok {
		return wire.Bad("应用不属于本环境"), nil
	} else {
		in["appid"] = normApp
	}
	return mutateGlobalParameter(r.Context(), tx, r.Method, r.PathValue("project"), wire.Actor(r), in, opts, false)
}

// DeploymentGlobalParameter is the value resolved by an environment-owned job.
type DeploymentGlobalParameter struct {
	App, Key           string
	Value, Description *string
	Encrypt            *bool
}

// StoreDeploymentGlobalParameter participates in the transaction advancing the
// job cursor. A literal string of asterisks is a real deployment value.
func StoreDeploymentGlobalParameter(ctx context.Context, tx *sql.Tx, env, user string, param DeploymentGlobalParameter, credential string) (wire.Response, error) {
	in := wire.Object{"appid": param.App, "key": param.Key}
	if param.Value != nil {
		in["value"] = *param.Value
	}
	if param.Description != nil {
		in["description"] = *param.Description
	}
	if param.Encrypt != nil {
		in["encrypt"] = *param.Encrypt
	}
	return mutateGlobalParameter(ctx, tx, http.MethodPut, env, user, in, wire.Options{CredentialKey: credential}, true)
}

func mutateGlobalParameter(ctx context.Context, tx *sql.Tx, method, env, user string, in wire.Object, opts wire.Options, deploymentInput bool) (wire.Result, error) {
	key, app := wire.Str(in["key"]), wire.Str(in["appid"])
	if !wire.RuleVariable.MatchString(key) || !wire.RuleVariable.MatchString(app) {
		return wire.Bad("appid和key须为1到64位英文、数字、点、下划线或短横线"), nil
	}
	if strings.EqualFold(app, "ALL") {
		app = "ALL"
	} else if !deploymentInput && strings.TrimSpace(env) != "" && app != strings.TrimSpace(env) {
		// Allow legacy single-app alias when set explicitly via deploymentInput; interactive mutations enforce K02.
		if _, ok := ValidateAppScope(env, "", app); !ok {
			return wire.Bad("应用不属于本环境"), nil
		}
	}
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return wire.Result{}, err
	}
	const current = ` FROM delivery_parameter_versions WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND key_name=$2`
	if method == http.MethodDelete {
		if _, err := tx.ExecContext(ctx, "DELETE"+current, app, key); err != nil {
			return wire.Result{}, err
		}
	} else {
		var id, prior, priorTag string
		err := tx.QueryRowContext(ctx, "SELECT id,coalesce(key_value,''),coalesce(encrypt_tag,'')"+current+" ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1", app, key).Scan(&id, &prior, &priorTag)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return wire.Result{}, err
		}
		value := wire.Str(in["value"])
		wasProtected := wire.ParameterValueSensitive(prior, priorTag)
		protected := deploymentInput && exists && wasProtected
		if in["encrypt"] != nil {
			parsed, e := strconv.ParseBool(wire.Str(in["encrypt"]))
			if e != nil {
				return wire.Bad("encrypt参数无效"), nil
			}
			protected = parsed
		}
		keepStored := deploymentInput && exists && in["value"] == nil
		if keepStored && protected != wasProtected {
			var reason string
			value, reason = wire.VisibleParameterValue(prior, priorTag, app+"/"+key, opts.CredentialKey, true)
			if reason != "" {
				return wire.Bad(reason), nil
			}
			keepStored = false
		}
		if keepStored {
			value = prior
		} else if !deploymentInput && value == wire.MaskedStorageKey && strings.HasPrefix(prior, wire.ProtectedGlobalPrefix) {
			value = prior
			protected = true
		} else if protected {
			raw, e := keyring.SealCredential(opts.CredentialKey, app+"/"+key, value)
			if e != nil {
				return wire.Bad("加密参数需要本地凭据密钥"), nil
			}
			value = wire.ProtectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(raw)
		}
		if !exists {
			id, err = wire.NewID()
			if err != nil {
				return wire.Result{}, err
			}
		}
		params := wire.Object{"appid": app, "keyName": key, "keyValue": value, "description": in["description"]}
		if err = putParameter(ctx, tx, "global", id, params, user, exists, false); err != nil {
			return wire.Result{}, err
		}
		tag := "0"
		if protected {
			tag = "1"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE delivery_parameter_versions SET encrypt_tag=$2 WHERE id=$1", id, tag); err != nil {
			return wire.Result{}, err
		}
	}
	if env != "" {
		if err := audit.Record(ctx, tx, env, user, "model.global-parameter."+method, app+"/"+key); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(nil), nil
}
