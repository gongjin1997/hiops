package legacyagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	providerUnavailable = "未配置节点运维提供方"
	providerUncertain   = "节点运维执行结果未确认，请核对提供方回执"
)

type lifecycleProvider struct {
	endpoint string
	token    string
	client   *http.Client
}

type lifecycleRequest struct {
	RequestID string `json:"requestId"`
	Scope     string `json:"scope"`
	Kind      string `json:"kind"`
	Action    string `json:"action"`
	ID        int    `json:"id,omitempty"`
}

type lifecycleObservation struct {
	ID      int    `json:"id"`
	State   *int   `json:"state,omitempty"`
	Version string `json:"version,omitempty"`
}

type lifecycleResponse struct {
	Status       string                 `json:"status"`
	Observations []lifecycleObservation `json:"observations,omitempty"`
}

func readProvider() *lifecycleProvider {
	raw := strings.TrimSpace(os.Getenv("LIVEOPS_AGENT_LIFECYCLE_URL"))
	token := strings.TrimSpace(os.Getenv("LIVEOPS_AGENT_LIFECYCLE_TOKEN"))
	if raw == "" || token == "" {
		return nil
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.User != nil || endpoint.Host == "" || endpoint.Fragment != "" || endpoint.RawQuery != "" {
		return nil
	}
	ip := net.ParseIP(endpoint.Hostname())
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return nil
	}
	return &lifecycleProvider{endpoint: endpoint.String(), token: token, client: &http.Client{
		Timeout: 45 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (p *lifecycleProvider) perform(ctx context.Context, in lifecycleRequest) (lifecycleResponse, error) {
	var out lifecycleResponse
	data, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(data))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return out, fmt.Errorf("unexpected provider HTTP status %d", res.StatusCode)
	}
	body := json.NewDecoder(io.LimitReader(res.Body, 2<<20))
	body.DisallowUnknownFields()
	if err := body.Decode(&out); err != nil {
		return out, err
	}
	if err := body.Decode(new(any)); err != io.EOF {
		return out, errors.New("unexpected provider trailing content")
	}
	switch out.Status {
	case "completed", "pending", "rejected":
		return out, nil
	default:
		return out, errors.New("unsupported provider status")
	}
}

func (s Service) lifecycle(r *http.Request, t table, kind, action string, in doc) (doc, error) {
	if action == "scan" {
		return s.scanNodeStates(r, t, kind, in)
	}
	if action == "refresh" {
		useRuntime := s.heartbeats.Matches(r.PathValue("project"), app(r)) && s.heartbeats.operation(kind) != ""
		if s.scanLock != nil {
			return s.refreshManagedHeartbeat(r, t, kind, useRuntime)
		}
		if useRuntime {
			return s.refreshFromHeartbeatProvider(r, t, kind)
		}
		if kind == "router" && s.provider == nil {
			return s.refreshManagedHeartbeat(r, t, kind, false)
		}
	}
	id := num(in[t.idKey()])
	bulk := action == "refresh"
	if bulk {
		id = 0
	} else if id <= 0 {
		return fail(t.idError), nil
	}
	if !bulk {
		legacySite := false
		if kind == "agent" && s.agentMaintenance != nil && (action == "install" || action == "upgrade" || action == "uninstall") {
			version, _ := in["version"].(string)
			result, err := s.agentMaintenance(r, action, version, id)
			if err != nil {
				if r.Header.Get("X-LiveOps-Agent-Binding") != "" {
					return fail("维护任务未受理。请重新核对当前目录、节点绑定和已验证发行。"), nil
				}
				return fail("已登记节点的安装维护任务未受理"), nil
			}
			legacySite = result.LegacySite
			if !legacySite {
				code := "200"
				if result.Status != "queued" && result.Status != "leased" && result.Status != "succeeded" {
					code = "201"
				}
				out := lifecycleResult(code, result.Message, result.ID)
				out["status"], out["statusUrl"], out["operateLogId"] = result.Status, result.StatusURL, result.LogID
				return out, nil
			}
		}
		var hostname, address string
		err := s.db.QueryRowContext(r.Context(), "SELECT coalesce(host_name,''),coalesce(host_ip,'') FROM "+t.name+" WHERE app_id=$1 AND id=$2", app(r), id).Scan(&hostname, &address)
		if errors.Is(err, sql.ErrNoRows) {
			return tableDenied(t, id), nil
		}
		if err != nil {
			return nil, err
		}
		if (kind == "master" || kind == "router") && s.nativeRole != nil && (action == "install" || action == "upgrade" || action == "uninstall") {
			version, _ := in["version"].(string)
			architecture, _ := in["archType"].(string)
			receipt, matched, err := s.nativeRole(r, kind, action, version, architecture, id)
			if err != nil {
				return fail(err.Error()), nil
			}
			if matched {
				return lifecycleResult("200", "节点角色维护已受理，可按请求编号查询回执", receipt), nil
			}
		}
		if kind == "agent" && s.nativeProvision != nil && !legacySite && (action == "install" || action == "upgrade" || action == "uninstall") {
			version, _ := in["version"].(string)
			receipt, matched, err := s.nativeProvision(r, action, version, hostname, address)
			if err != nil {
				return fail("已登记节点的安装维护任务未受理"), nil
			}
			if matched {
				return lifecycleResult("200", "本地节点维护已受理，可按请求编号查询回执", receipt), nil
			}
		}
		if action == "install" || action == "upgrade" || action == "uninstall" {
			if out, site, siteErr := s.siteRoleLifecycle(r, kind, action, id); site || siteErr != nil {
				return out, siteErr
			}
		}
		if s.roleAction != nil && (action == "start" || action == "stop") {
			result, matched, err := s.roleAction(r, kind, action, id)
			if err != nil {
				return fail(err.Error()), nil
			}
			if matched {
				return roleActionResponse(r, result), nil
			}
			if out, site, siteErr := s.siteRoleLifecycle(r, kind, action, id); site || siteErr != nil {
				return out, siteErr
			}
			return fail("该角色尚无本环境已确认的监督器安装或旧站点角色登记"), nil
		}
		if s.nativeAction != nil && (action == "start" || action == "stop") {
			receipt, matched, err := s.nativeAction(r, action, hostname, address)
			if err != nil {
				return fail("已登记节点的本地服务动作未受理"), nil
			}
			if matched {
				return lifecycleResult("200", "本地服务动作已受理，可按请求编号查询回执", receipt), nil
			}
		}

	}
	// Prefer the released topology provider for refresh when configured.
	// The native fallback only updates state for the already-bound directory.
	if action == "refresh" && (s.provider == nil || s.nativeRole != nil && (kind == "master" || kind == "router")) {
		out, matched, err := s.scanRegisteredNodes(r, t, kind, action)
		if err != nil || matched || out != nil && s.provider == nil {
			return out, err
		}
	}
	if s.provider == nil {
		return fail(providerUnavailable), nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	requestID := hex.EncodeToString(nonce[:])
	// Audit dispatch before crossing the network boundary. The operator can use
	// this reference to reconcile a timeout without issuing another operation.
	ctx := r.Context()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO ap_operate_log_t (app_id,target_type,target_id,operate_type,
		operate_result,operate_log,created_by,created_date) VALUES($1,$2,nullif($3,0),$4,'dispatched',$5,$6,now())`,
		app(r), kind, id, action, requestID, actor(r)); err != nil {
		return nil, err
	}
	result, err := s.provider.perform(ctx, lifecycleRequest{requestID, app(r), kind, action, id})
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		_, _ = s.db.ExecContext(recordCtx, "UPDATE ap_operate_log_t SET operate_result='unknown' WHERE app_id=$1 AND operate_log=$2", app(r), requestID)
		return lifecycleResult("201", providerUncertain, requestID), nil
	}
	if err := s.recordProviderResult(recordCtx, t, app(r), id, requestID, result); err != nil {
		_, _ = s.db.ExecContext(recordCtx, "UPDATE ap_operate_log_t SET operate_result='unknown' WHERE app_id=$1 AND operate_log=$2", app(r), requestID)
		return lifecycleResult("201", providerUncertain, requestID), nil
	}
	switch result.Status {
	case "completed":
		return lifecycleResult("200", "节点运维操作完成", requestID), nil
	case "pending":
		return lifecycleResult("200", "节点运维操作执行中", requestID), nil
	default:
		return lifecycleResult("201", "节点运维提供方拒绝执行", requestID), nil
	}
}

func roleActionResponse(r *http.Request, result RoleActionResult) doc {
	code := "201"
	switch result.Status {
	case "succeeded":
		code = "200"
	case "queued", "leased":
		code = "202"
	}
	out := lifecycleResult(code, result.Message, result.ID)
	out["status"] = result.Status
	if result.ID != "" {
		out["statusUrl"] = "/liveops/api/v1/environments/" + url.PathEscape(r.PathValue("project")) + "/role-lifecycle/" + url.PathEscape(result.ID)
	}
	return out
}

func lifecycleResult(code, summary, requestID string) doc {
	return doc{"code": code, "message": summary, "requestId": requestID}
}

func (s Service) recordProviderResult(ctx context.Context, t table, scope string, requestedID int, requestID string, result lifecycleResponse) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := map[int]bool{}
	for _, current := range result.Observations {
		if result.Status != "completed" || current.ID <= 0 || (requestedID > 0 && requestedID != current.ID) ||
			seen[current.ID] || (current.State != nil && (*current.State < -32768 || *current.State > 32767)) ||
			len(current.Version) > 256 {
			return errors.New("invalid observation")
		}
		seen[current.ID] = true
		updated, err := tx.ExecContext(ctx, "UPDATE "+t.name+
			" SET state=coalesce($3,state),version=coalesce(nullif($4,''),version) WHERE app_id=$1 AND id=$2",
			scope, current.ID, current.State, current.Version)
		if err != nil {
			return err
		}
		count, err := updated.RowsAffected()
		if err != nil || count != 1 {
			return errors.New("observation references an unknown node")
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ap_operate_log_t SET operate_result=$3 WHERE app_id=$1 AND operate_log=$2",
		scope, requestID, result.Status); err != nil {
		return err
	}
	return tx.Commit()
}
