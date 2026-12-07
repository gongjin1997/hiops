package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

type cloudAccountAuthorization struct {
	key, token string
	projects   map[string]bool
	keys       []string
}

func readCloudAccountAuthorization(cfg CloudCatalogSettings) (*cloudAccountAuthorization, error) {
	if cfg.AccountAuthKey == "" && cfg.AccountAuthToken == "" && cfg.AccountAuthProjects == "" && cfg.AccountAuthOperations == "" {
		return nil, nil
	}
	validHeader := func(value string, max int) bool {
		return value != "" && strings.TrimSpace(value) == value && len(value) <= max && !strings.ContainsAny(value, "\r\n\x00")
	}
	if !validHeader(cfg.AccountAuthKey, 255) || !validHeader(cfg.AccountAuthToken, 4096) || len(cfg.AccountAuthProjects) > 8192 || len(cfg.AccountAuthOperations) > 8192 {
		return nil, errors.New("云连接批量授权需要有效的操作键、凭据和项目范围")
	}
	scopes := &cloudAccountAuthorization{key: cfg.AccountAuthKey, token: cfg.AccountAuthToken, projects: map[string]bool{}}
	for _, project := range strings.Split(cfg.AccountAuthProjects, ",") {
		project = strings.TrimSpace(project)
		if !validCloudComputeID(project) || scopes.projects[project] {
			return nil, errors.New("云连接批量授权项目范围无效")
		}
		scopes.projects[project] = true
	}
	seen := map[string]bool{}
	for _, key := range strings.Split(cfg.AccountAuthOperations, ",") {
		key = strings.TrimSpace(key)
		if !validHeader(key, 255) || seen[key] {
			return nil, errors.New("云连接批量授权操作列表无效")
		}
		seen[key] = true
		scopes.keys = append(scopes.keys, key)
	}
	return scopes, nil
}

func (s service) accountAuthorization() *cloudAccountAuthorization {
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return nil
	}
	return s.provider.cloudRuntime.accountAuthorization
}

func (s service) saveAuthorizedCloudConnection(r *http.Request, tx *sql.Tx, row document) error {
	rules := s.accountAuthorization()
	if rules == nil {
		if err := saveDocument(r.Context(), tx, cloudAccountFamily, row.string("id"), row); err != nil {
			return err
		}
		return tx.Commit()
	}
	return s.applyCloudAccountAuthorization(r, tx, row, false)
}

func (s service) applyCloudAccountAuthorization(r *http.Request, tx *sql.Tx, row document, remove bool) error {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	rules := s.accountAuthorization()
	project, id := row.string("project"), row.string("id")
	if r.Header.Get("LiveOps-Role") != "admin" || !validCloudComputeID(actor) || !rules.projects[project] {
		return modelError("云连接批量授权需要当前环境管理员与已登记项目")
	}
	action := "grant"
	if remove {
		action = "revoke"
	}
	if r.Method != http.MethodPost {
		return modelError("云连接批量授权请求方法无效")
	}
	prior := row.string("accountAuthPhase")
	if pendingCloudAccountAuthorization(row) || (!remove && prior != "") {
		return modelError("云连接授权仍待核对")
	}
	// Runtime grants belong to the project, independent of the connector's
	// enterprise label. Never revoke an authorization shared by another row.
	var shared bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id<>$2 AND payload->>'appId'=$3 AND payload->>'project'=$4)`,
		cloudAccountFamily, id, app, project).Scan(&shared); err != nil {
		return err
	}
	if shared {
		return modelError("项目已由另一条云连接使用，需先核对项目授权归属")
	}
	key := "appdeploy-cloud-account-" + resourceNetworkID(app, id, project, action)
	row["accountAuthPhase"], row["accountAuthKey"] = action+"-dispatching", key
	if err := saveDocument(ctx, tx, cloudAccountFamily, id, row); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	outcome, callErr := s.provider.cloudRuntime.requestCloudAccountAuthorization(ctx, app, actor, project, key, remove)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	if outcome == "confirmed" && remove || outcome == "rejected" && !remove {
		result, err := s.db.ExecContext(persist, `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
 AND payload->>'accountAuthKey'=$4 AND payload->>'accountAuthPhase'=$5`, cloudAccountFamily, id, app, key, action+"-dispatching")
		if err := confirmCloudAccountMutation(result, err); err != nil {
			return err
		}
		return callErr
	}
	state := action + "-unconfirmed"
	switch {
	case outcome == "confirmed":
		state = "active"
	case outcome == "rejected":
		state = prior
	}
	result, err := s.db.ExecContext(persist, `UPDATE liveops_deployment_doc SET payload=(payload-'accountAuthKey') ||
 jsonb_build_object('accountAuthPhase',$6::text) WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
 AND payload->>'accountAuthKey'=$4 AND payload->>'accountAuthPhase'=$5`, cloudAccountFamily, id, app, key, action+"-dispatching", state)
	if err := confirmCloudAccountMutation(result, err); err != nil {
		return err
	}
	row["accountAuthPhase"] = state
	delete(row, "accountAuthKey")
	return callErr
}

func confirmCloudAccountMutation(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return modelError("云连接授权记录状态已变化，请核对提供方处理结果")
	}
	return nil
}

func (c *CloudRuntime) requestCloudAccountAuthorization(ctx context.Context, app, actor, project, key string, remove bool) (string, error) {
	rules := c.accountAuthorization
	mode := "false"
	if remove {
		mode = "true"
	}
	wire, err := json.Marshal(document{"appid": project, "appKeys": rules.keys, "isDelete": mode})
	if err != nil {
		return "rejected", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(wire))
	if err != nil {
		return "rejected", modelError("云连接批量授权请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", app)
	req.Header.Set("userid", actor)
	req.Header.Set("appkey", rules.key)
	req.Header.Set("Authorization", rules.token)
	req.Header.Set("Idempotency-Key", key)
	res, err := c.client.Do(req)
	if err != nil {
		return "unconfirmed", modelError("未收到批量权限操作的回执")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusBadRequest {
		return "rejected", modelError("云提供方拒绝批量权限操作")
	}
	if res.StatusCode != http.StatusOK {
		return "unconfirmed", modelError("未收到批量权限操作的回执")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(raw) > 65536 {
		return "unconfirmed", modelError("批量权限操作回执无效")
	}
	out, err := decodeDocument(raw)
	if err != nil || out == nil {
		return "unconfirmed", modelError("批量权限操作回执无效")
	}
	if code := out.string("code"); code != "" && code != "200" || out.string("success") == "false" || objectField(out, "data").string("success") == "false" {
		return "rejected", modelError("云提供方拒绝批量权限操作")
	}
	if out.string("code") == "200" || out.string("status") == "200" || out.string("success") == "true" {
		return "confirmed", nil
	}
	return "unconfirmed", modelError("未收到批量权限操作的有效确认")
}

func pendingCloudAccountAuthorization(row document) bool {
	phase := row.string("accountAuthPhase")
	return phase != "" && phase != "active"
}
