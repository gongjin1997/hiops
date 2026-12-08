package delivery

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const GlobalParameterPath = httpx.LegacyPrefix + "/model/api/" + httpx.LegacyGlobalParamSegment + "/global/param"
const protectedGlobalPrefix = httpx.LegacySecretPrefix

// RestoreGlobalParameter writes one value using the same parsing, encryption,
// version pointer and audit behavior as the global-parameter API.
func RestoreGlobalParameter(tx *sql.Tx, r *http.Request, app, key, value string, description *string, encrypt *bool, opts Options) (wire.Response, error) {
	in := object{"appid": app, "key": key, "value": value}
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
	clear, err := visibleParameterValue(value, "", app+"/"+key, localKey, true)
	if err != "" {
		return value
	}
	return clear
}

func (s service) registerGlobalParameters(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		mountExact(mux, wrap, method, GlobalParameterPath, func(w http.ResponseWriter, r *http.Request) {
			in, err := legacyInputs(r)
			if err != nil {
				wire.Write(w, r, bad("请求体格式错误"))
				return
			}
			writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
				if method == "GET" {
					return s.readGlobalParameters(tx, r, in, opts)
				}
				return s.writeGlobalParameter(tx, r, in, opts)
			})
		})
	}
}

func (s service) readGlobalParameters(tx *sql.Tx, r *http.Request, in object, opts Options) (result, error) {
	appids := str(in["extAppids"])
	if strings.TrimSpace(appids) == "" {
		return bad("extAppids不能为空"), nil
	}
	reveal := false
	if flag := r.URL.Query().Get("decrypt"); flag != "" {
		parsed, err := strconv.ParseBool(flag)
		if err != nil {
			return bad("decrypt参数无效"), nil
		}
		reveal = parsed
	}
	// Match the environment data selected by the platform. The scope in this
	// filter names applications inside that environment, including the ALL view.
	const query = `SELECT key_name,coalesce(key_value,''),coalesce(appid,''),coalesce(description,''),coalesce(encrypt_tag,''),
 coalesce((extract(epoch from created_time)*1000)::bigint,version_time),coalesce((extract(epoch from last_updated_time)*1000)::bigint,version_time)
 FROM legacy_deploy_parameter_version WHERE parameter_type='global' AND version_tag='last' AND ($1='' OR key_name=$1)
 AND ($2 OR appid=ANY($3)) ORDER BY appid,key_name,id`
	apps := strings.Split(appids, ",")
	for i := range apps {
		apps[i] = strings.TrimSpace(apps[i])
	}
	rows, err := tx.QueryContext(r.Context(), query, str(in["key"]), appids == "ALL", pq.Array(apps))
	if err != nil {
		return result{}, err
	}
	defer rows.Close()
	out := []object{}
	for rows.Next() {
		var k, value, app, desc, tag string
		var created, updated int64
		if err = rows.Scan(&k, &value, &app, &desc, &tag, &created, &updated); err != nil {
			return result{}, err
		}
		protected := tag == "1" || tag == "true" || strings.HasPrefix(value, protectedGlobalPrefix)
		var problem string
		value, problem = visibleParameterValue(value, tag, app+"/"+k, opts.CredentialKey, reveal)
		if problem != "" {
			return bad(problem), nil
		}
		out = append(out, object{"key": k, "value": value, "appid": app, "description": desc, "createTime": created, "updateTime": updated, "encrypt": protected})
	}
	return success(out), rows.Err()
}
func (s service) writeGlobalParameter(tx *sql.Tx, r *http.Request, in object, opts Options) (result, error) {
	return mutateGlobalParameter(r.Context(), tx, r.Method, r.PathValue("project"), actor(r), in, opts, false)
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
	in := object{"appid": param.App, "key": param.Key}
	if param.Value != nil {
		in["value"] = *param.Value
	}
	if param.Description != nil {
		in["description"] = *param.Description
	}
	if param.Encrypt != nil {
		in["encrypt"] = *param.Encrypt
	}
	return mutateGlobalParameter(ctx, tx, http.MethodPut, env, user, in, Options{CredentialKey: credential}, true)
}

func mutateGlobalParameter(ctx context.Context, tx *sql.Tx, method, env, user string, in object, opts Options, deploymentInput bool) (result, error) {
	key, app := str(in["key"]), str(in["appid"])
	if !ruleVariable.MatchString(key) || !ruleVariable.MatchString(app) {
		return bad("appid和key须为1到64位英文、数字、点、下划线或短横线"), nil
	}
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return result{}, err
	}
	const current = ` FROM legacy_deploy_parameter_version WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND key_name=$2`
	if method == http.MethodDelete {
		if _, err := tx.ExecContext(ctx, "DELETE"+current, app, key); err != nil {
			return result{}, err
		}
	} else {
		var id, prior, priorTag string
		err := tx.QueryRowContext(ctx, "SELECT id,coalesce(key_value,''),coalesce(encrypt_tag,'')"+current+" ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1", app, key).Scan(&id, &prior, &priorTag)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result{}, err
		}
		value := str(in["value"])
		wasProtected := parameterValueSensitive(prior, priorTag)
		protected := deploymentInput && exists && wasProtected
		if in["encrypt"] != nil {
			parsed, e := strconv.ParseBool(str(in["encrypt"]))
			if e != nil {
				return bad("encrypt参数无效"), nil
			}
			protected = parsed
		}
		keepStored := deploymentInput && exists && in["value"] == nil
		if keepStored && protected != wasProtected {
			var reason string
			value, reason = visibleParameterValue(prior, priorTag, app+"/"+key, opts.CredentialKey, true)
			if reason != "" {
				return bad(reason), nil
			}
			keepStored = false
		}
		if keepStored {
			value = prior
		} else if !deploymentInput && value == maskedStorageKey && strings.HasPrefix(prior, protectedGlobalPrefix) {
			value = prior
			protected = true
		} else if protected {
			raw, e := objectstore.SealCredential(opts.CredentialKey, app+"/"+key, value)
			if e != nil {
				return bad("加密参数需要本地凭据密钥"), nil
			}
			value = protectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(raw)
		}
		if !exists {
			id, err = wire.NewID()
			if err != nil {
				return result{}, err
			}
		}
		params := object{"appid": app, "keyName": key, "keyValue": value, "description": in["description"]}
		if err = putParameter(ctx, tx, "global", id, params, user, exists, false); err != nil {
			return result{}, err
		}
		tag := "0"
		if protected {
			tag = "1"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_parameter_version SET encrypt_tag=$2 WHERE id=$1", id, tag); err != nil {
			return result{}, err
		}
	}
	if env != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", env, user, "model.global-parameter."+method, app+"/"+key); err != nil {
			return result{}, err
		}
	}
	return success(nil), nil
}
