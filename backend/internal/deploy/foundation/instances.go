package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"

	"hiops/internal/configcenter"
	"hiops/internal/deploy/binding"
	"hiops/internal/execution"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

// 同时考虑独立主机名、host:port 和带协议的连接地址。共享范围不接受回环或未指定地址。
func localAddress(value string) bool {
	if _, address, ok := strings.Cut(value, "://"); ok {
		value = address
	}
	ip, err := netip.ParseAddr(value)
	if err != nil {
		u, err := url.Parse("//" + value)
		if err != nil {
			return false
		}
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return true
		}
		ip, _ = netip.ParseAddr(host)
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast()
}

func plain(value string) bool {
	if _, address, ok := strings.Cut(value, "://"); ok {
		if u, err := url.Parse("//" + address); err != nil || u.User != nil {
			return false
		}
	}
	return len(value) <= 2000 && value == strings.TrimSpace(value) &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && !configcenter.Protected(value) && !scriptread.CredentialValue(value)
}

func outputs(keys []string, params map[string]string) map[string]string {
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		value := params[key]
		if value == "" || reserved(key) || !plain(value) {
			return nil
		}
		values[key] = value
	}
	return values
}

// 同一个本机端口在不同节点可分别使用。外部服务不因检查节点、名称或版本不同而重复登记。
func endpoint(local bool, node string, values map[string]string) string {
	if !local {
		node = ""
	} else if len(values) == 2 {
		// 本机一个监听地址只能被一项服务占用。参数前缀不能改变端口的归属。
		for key, host := range values {
			if prefix, ok := strings.CutSuffix(key, "_HOST"); ok && host == "127.0.0.1" {
				if port := values[prefix+"_PORT"]; port != "" {
					values = map[string]string{"host": host, "port": port}
				}
				break
			}
		}
	}
	data, _ := json.Marshal([]any{node, values})
	return store.TokenDigest(string(data))
}

const fromInstances = `
 FROM deploy_foundation_instances a
 JOIN deploy_foundations f ON f.environment_id=a.environment_id AND f.template_id=a.template_id
 JOIN node_agents n ON n.environment_id=a.environment_id AND n.id=a.node_id
 JOIN deploy_stacks d ON d.environment_id=a.environment_id AND d.id=a.stack_id AND d.template_id=f.template_id
  AND d.template_revision IN (f.install_revision,f.check_revision)
 JOIN exec_runs r ON ` + binding.RunJoin

// 只认检查脚本在原节点的真实成功回执，人工确认、旧执行或其他节点均不能发布参数。
const confirmed = `EXISTS (
 SELECT 1 FROM exec_steps s
 JOIN exec_targets t ON t.run_id=s.run_id AND t.step_id=s.id
 JOIN ops_job_targets o ON o.environment_id=a.environment_id AND t.external_ref='basic:'||o.environment_id||':'||o.id
 JOIN ops_jobs j ON j.environment_id=o.environment_id AND j.id=o.job AND j.run_id=r.id
 WHERE s.run_id=r.id AND s.step_key='check' AND s.executor_type='script' AND s.status='succeeded'
  AND t.target_kind='host' AND t.target_key=n.name AND t.status='succeeded'
  AND o.node_id=n.id AND o.node_name=n.name AND o.status='success' AND o.receipt IS NOT NULL
  AND j.kind='runscript' AND j.parameters->>'scriptId'=c.steps->0->'config'->>'scriptId'
  AND j.parameters->>'scriptDigest'=c.steps->0->'config'->>'scriptDigest'
  AND j.parameters->>'scriptRevision'=f.check_binding::text AND j.parameters->>'user'=c.steps->0->'config'->>'execUser'
  AND NOT EXISTS (SELECT 1 FROM unnest(f.output_keys) k WHERE j.parameters->'parameters'->>k IS DISTINCT FROM d.parameters->>k))`

// Instances 在计划页读取时只显示可复用的字段。保存计划时给出当前堆栈号，锁住并重读。
func Instances(ctx context.Context, tx *sql.Tx, env, stack string) ([]FoundationInstance, error) {
	query := `SELECT a.id,a.name,a.template_id,i.name,i.version,d.parameters->>'software.host',f.local_only,a.source,d.id,
 r.status,r.finished_at,a.node_id,a.endpoint,f.output_keys,d.parameters,
 n.disabled_at IS NULL AND n.retired_at IS NULL AND n.name=d.parameters->>'software.host',
 ` + available + `, ` + confirmed + fromInstances + versions + `
 WHERE a.environment_id=$1 AND a.archived_at IS NULL AND f.archived_at IS NULL AND ($2='' OR a.stack_id=$2)
 ORDER BY d.seq DESC`
	if stack != "" {
		if err := store.LockScripts(ctx, tx, env, true); err != nil {
			return nil, err
		}
		query += " FOR SHARE OF a,f,d,r,n,i,c"
	}
	return store.Rows(ctx, tx, func(row *sql.Rows, v *FoundationInstance) error {
		var keys []string
		var data []byte
		var node, stamp string
		var finished sql.NullTime
		var active, ready, checked bool
		err := row.Scan(&v.ID, &v.Name, &v.PlanID, &v.Software, &v.Version, &v.Host, &v.LocalOnly, &v.Source, &v.StackID, &v.Status, &finished,
			&node, &stamp, pq.Array(&keys), &data, &active, &ready, &checked)
		if err != nil {
			return err
		}
		v.Values = map[string]string{}
		switch {
		case !active:
			v.Reason = "原执行节点已变更或停用"
		case !ready:
			v.Reason = "方案、执行账号或脚本已失效"
		case !execution.IsTerminalStatus(v.Status):
			v.Reason = "等待执行结束或人工核对"
		case v.Status != execution.StatusSucceeded || !finished.Valid:
			v.Reason = "最近一次执行未成功，请查看部署记录"
		case !checked:
			v.Reason = "缺少节点检查成功回执，请重新检查"
		default:
			var params map[string]string
			if err = json.Unmarshal(data, &params); err != nil {
				return err
			}
			values := outputs(keys, params)
			if len(values) == 0 || endpoint(v.LocalOnly, node, values) != stamp {
				v.Reason = "连接参数已变更，请重新核对"
			} else {
				v.Values = values
				v.CheckedAt = finished.Time.UTC().Format(time.RFC3339Nano)
			}
		}
		return nil
	}, query, env, stack)
}
