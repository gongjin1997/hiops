package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

// Launch 只补齐普通模板启动输入和登记所需的标识。堆栈负责参数解析、权限检查、执行与重试。
type Launch struct {
	Installation                   *Installation
	ID, Name, Version, Revision    string
	Parameters                     map[string]json.RawMessage
	source, previous, host, planID string
}

type previous struct {
	id, name, host, node, endpoint string
	params                         map[string]string
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func prior(ctx context.Context, q rowReader, env, plan, stack string, lock bool) (p previous, err error) {
	query := `SELECT a.id,a.name,d.parameters->>'software.host',a.node_id,a.endpoint,d.parameters,r.status` + fromInstances + `
 WHERE a.environment_id=$1 AND a.stack_id=$2 AND ($3='' OR a.template_id=$3) AND a.archived_at IS NULL AND f.archived_at IS NULL`
	if lock {
		query += " FOR UPDATE OF a,r"
	}
	var data []byte
	var status string
	err = q.QueryRowContext(ctx, query, env, stack, plan).Scan(&p.id, &p.name, &p.host, &p.node, &p.endpoint, &data, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return p, staleRecord()
	}
	if err != nil {
		return
	}
	if !execution.IsTerminalStatus(status) {
		return p, httpx.ReleaseConflict("部署仍在执行或等待核对，请先在部署记录处理")
	}
	err = json.Unmarshal(data, &p.params)
	return
}

func Resolve(ctx context.Context, db registry, env string, in FoundationStart) (*Launch, error) {
	p, err := Plan(ctx, db, env, in.PlanID)
	if err != nil {
		return nil, err
	}
	a, err := resolve(ctx, db, env, p, in)
	if err == nil && a.Installation != nil && a.Installation.ID != in.MediaID {
		return nil, httpx.ReleaseConflict("适用安装介质已变化，请重新选择节点并确认介质")
	}
	return a, err
}

type registry interface {
	store.Queryer
	rowReader
}

func resolve(ctx context.Context, db registry, env string, p FoundationPlan, in FoundationStart) (*Launch, error) {
	var err error
	a := &Launch{ID: store.UID(), Name: in.Name, source: in.Action, host: in.Host, planID: p.ID, previous: in.PreviousStackID,
		Version: p.CheckVersion, Revision: p.CheckRevision, Parameters: map[string]json.RawMessage{}}
	fields := p.CheckInputs
	switch in.Action {
	case Install, Existing:
		if !validName(in.Name) || !validName(in.Host) || strings.Contains(in.Host, ",") || a.previous != "" {
			return nil, ops.BasicInvalid("请填写实例名称并选择一个执行节点")
		}
		if in.Action == Install {
			fields = p.InstallInputs
			a.Version, a.Revision = p.Version, p.InstallRevision
			if p.Preset != "" {
				a.set(InstanceParam, a.ID)
			}
		}
	case Recheck:
		if a.previous == "" || in.Name != "" || in.Host != "" || len(in.Parameters) > 0 {
			return nil, ops.BasicInvalid("复核沿用原实例的节点和参数，不能修改")
		}
		old, err := prior(ctx, db, env, p.ID, a.previous, false)
		if err != nil {
			return nil, err
		}
		a.ID, a.Name, a.host = old.id, old.name, old.host
		in.Parameters = map[string]string{}
		for _, field := range fields {
			if v, ok := old.params[field.Key]; ok {
				in.Parameters[field.Key] = v
			}
		}
	default:
		return nil, ops.BasicInvalid("请选择安装、接入已有或重新检查")
	}
	for key, value := range in.Parameters {
		if !plain(value) || !slices.ContainsFunc(fields, func(f contract.TemplateParam) bool { return f.Key == key }) {
			return nil, ops.BasicInvalid("只能填写本次操作声明的普通参数，不能传入凭据、换行或首尾空格")
		}
		a.set(key, value)
	}
	if p.Preset == kubeadm {
		values, e := canonical(fields, in.Parameters)
		if e != nil {
			return nil, e
		}
		if e = validateCluster(values, a.source == Install); e != nil {
			return nil, e
		}
	}
	if a.source == Install && p.RequiresMedia {
		a.Installation, err = a.selectMedia(ctx, db, env, false)
		if err != nil {
			return nil, err
		}
	} else if in.MediaID != "" {
		return nil, ops.BasicInvalid("接入、复检和不需要介质的方案不能指定安装文件")
	}
	a.set(HostParam, a.host)
	return a, nil
}

func (a *Launch) set(key, value string) {
	a.Parameters[key], _ = json.Marshal(value)
}

func (a *Launch) checkedNode(ctx context.Context, tx *sql.Tx, env string, p FoundationPlan) (string, error) {
	var node string
	err := tx.QueryRowContext(ctx, `SELECT id FROM node_agents WHERE environment_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL AND last_seen>=now()-`+agentproto.OnlineWindowSQL+` FOR SHARE`, env, a.host).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ops.BasicInvalid("请选择已接入且在线的可用执行节点")
	}
	if err != nil {
		return "", err
	}
	scripts := []string{p.checkID}
	if a.source == Install {
		scripts = append(scripts, p.installID)
	}
	for _, id := range scripts {
		sync, err := ops.PrecheckScriptTargetsTx(ctx, tx, env, id, []string{a.host})
		if err != nil {
			return "", err
		}
		if !sync.Ready {
			return "", ops.BasicInvalid(sync.Reason + "。" + sync.ActionHint)
		}
		if len(sync.Nodes) != 1 || sync.Nodes[0].NodeID != node {
			return "", staleRecord()
		}
	}
	return node, nil
}

// Bind 与堆栈、运行及审计在同一环境写事务内提交。节点尚未收到脚本时不会留下半个实例。
func (a *Launch) Bind(ctx context.Context, tx *sql.Tx, env, stack, revision string, params map[string]string) error {
	if revision != a.Revision || params[HostParam] != a.host {
		return staleRecord()
	}
	if err := store.LockScripts(ctx, tx, env, true); err != nil {
		return err
	}
	p, err := Plan(ctx, tx, env, a.planID)
	if err != nil {
		return err
	}
	node, err := a.checkedNode(ctx, tx, env, p)
	if err != nil {
		return err
	}
	mediaID, platform, err := a.verifyMedia(ctx, tx, env, p, node)
	if err != nil {
		return err
	}
	key, err := connection(p, node, params)
	if err != nil {
		return err
	}
	if a.source == Recheck {
		old, err := prior(ctx, tx, env, p.ID, a.previous, true)
		if err != nil {
			return err
		}
		if old.id != a.ID || old.node != node || old.endpoint != key || old.host != a.host {
			return staleRecord()
		}
		return store.RequireOne(tx.ExecContext(ctx, `UPDATE deploy_foundation_instances SET stack_id=$4
 WHERE environment_id=$1 AND id=$2 AND stack_id=$3 AND archived_at IS NULL`, env, a.ID, a.previous, stack))
	}
	if err := unclaimed(ctx, tx, env, a.Name, key, node, params["SERVICE_DIR"]); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO deploy_foundation_instances
 (environment_id,id,name,template_id,node_id,endpoint,source,origin_stack_id,stack_id,media_id,install_platform) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8,nullif($9,''),nullif($10,'')::jsonb) ON CONFLICT DO NOTHING`,
		env, a.ID, a.Name, p.ID, node, key, a.source, stack, mediaID, platform)
	if err = store.RequireOne(result, err); errors.Is(err, store.ErrWriteCount) {
		return duplicateInstance()
	}
	return err
}

func connection(p FoundationPlan, node string, params map[string]string) (string, error) {
	values := outputs(p.Outputs, params)
	if len(values) == 0 {
		return "", ops.BasicInvalid("供产品复用的参数不能为空")
	}
	if !p.LocalOnly {
		for _, value := range values {
			if localAddress(value) {
				return "", ops.BasicInvalid("环境内共享需要其他节点可访问的地址。本机地址请使用仅限同一主机的方案")
			}
		}
	}
	return endpoint(p.LocalOnly, node, values), nil
}

// 目录只在执行节点上有意义。取首次登记的输入，复检不会把安装专用字段清掉。
func unclaimed(ctx context.Context, tx *sql.Tx, env, name, endpoint, node, dir string) error {
	if dir != "" && (!path.IsAbs(dir) || dir == "/" || path.Clean(dir) != dir) {
		return ops.BasicInvalid("实例目录请用完整的绝对路径，去掉多余的斜杠和相对路径")
	}
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT a.name=$2 OR a.endpoint=$3 FROM deploy_foundation_instances a
 JOIN deploy_stacks s ON s.environment_id=a.environment_id AND s.id=a.origin_stack_id
 WHERE a.environment_id=$1 AND a.archived_at IS NULL AND
 (a.name=$2 OR a.endpoint=$3 OR (a.node_id=$4 AND $5<>'' AND s.parameters->>'SERVICE_DIR'=$5))
 ORDER BY 1 DESC LIMIT 1`, env, name, endpoint, node, dir).Scan(&same)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if same {
		return duplicateInstance()
	}
	return httpx.ReleaseConflict("本机已有其他实例使用这个目录，请核对原实例或选择空目录")
}
func duplicateInstance() error {
	return httpx.ReleaseConflict("实例名称或连接目标已登记，请复用原实例，或先核对原记录")
}
