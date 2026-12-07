package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

type iacScriptRetry struct{ id, scope, fingerprint string }

func nativeScriptRetryKey(r *http.Request, in document) (iacScriptRetry, error) {
	var key iacScriptRetry
	headers := r.Header.Values("Idempotency-Key")
	if len(headers) == 0 {
		return key, nil
	}
	raw := headers[0]
	if len(headers) != 1 || len(raw) > 256 || raw == "" || raw != strings.TrimSpace(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return key, modelError("IaC 幂等标识无效")
	}
	seconds, err := readIACComponentTimeout(in)
	if err != nil {
		return key, err
	}
	hosts, err := json.Marshal(in["hosts"])
	if err != nil {
		return key, err
	}
	outputs := in["outputs"]
	if outputs == nil {
		outputs = document{}
	}
	outs, err := json.Marshal(outputs)
	if err != nil {
		return key, err
	}
	scope := resourceNetworkID("iac-native-script-idempotency-v1", r.PathValue("project"), appID(r), r.Header.Get("userid"), raw)
	key.id, key.scope = scope[:32], scope
	key.fingerprint = resourceNetworkID(in.string("agent"), in.string("execUser"), iacScriptDigest(in.string("script")), strconv.Itoa(seconds), string(hosts), string(outs))
	return key, nil
}

// A retry is a lookup under the submitting account and current environment
// grant. Keyed requests can recover their original job even when a node is
// offline, the installed registrations changed, or the HTTP response was lost.
func (s service) replayNativeScript(ctx context.Context, tx *sql.Tx, r *http.Request, key iacScriptRetry) (reply, bool, error) {
	if key.id == "" {
		return reply{}, false, nil
	}
	var env, app, actor, executor, scope, fingerprint string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'project',''),coalesce(payload->>'appid',''),coalesce(payload->>'createdBy',''),
 coalesce(payload->>'executor',''),coalesce(payload->>'scriptRequestScope',''),coalesce(payload->>'scriptRequestHash','')
 FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, iacJobFamily, key.id).Scan(&env, &app, &actor, &executor, &scope, &fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, false, nil
	}
	if err != nil {
		return reply{}, true, err
	}
	if env != r.PathValue("project") || app != appID(r) || actor != r.Header.Get("userid") || executor != NativeIACScriptExecutor || scope != key.scope || s.iacAgent.Authorize == nil {
		return reply{}, true, modelError("IaC 幂等标识已占用")
	}
	ok, err := s.iacAgent.Authorize(ctx, tx, actor)
	if err != nil {
		return reply{}, true, err
	}
	if !ok {
		return reply{}, true, modelError("当前环境的脚本授权已变更")
	}
	if fingerprint != key.fingerprint {
		return reply{}, true, modelError("相同幂等标识对应另一份脚本作业请求")
	}
	return reply{Code: "200", Data: document{"jobId": key.id}}, true, nil
}
