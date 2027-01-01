package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/ops"
)

// A declaration is portable between environments. Names resolve only in the
// selected environment. Neither a run nor a template can supply script bodies.
type FoundationDeclaration struct {
	Template   string            `json:"template" label:"软件方案名称" required:"true"`
	Version    string            `json:"version" label:"软件方案版本" required:"true"`
	Instance   string            `json:"instance" label:"环境内的实例名称" required:"true"`
	Action     string            `json:"action" enum:"install,existing,reuse" label:"安装、接入或复用" required:"true"`
	Host       string            `json:"host,omitempty" label:"安装或检查的节点名"`
	Parameters map[string]string `json:"parameters,omitempty" label:"安装或接入的普通参数"`
}

// The preview is also the admission proof. Generated instance and stack
// identifiers are deliberately excluded until a stack actually exists.
type FoundationTarget struct {
	EnvironmentName  string            `json:"environmentName" label:"环境名称"`
	EnvironmentClass string            `json:"environmentClass" label:"环境类型"`
	PlanID           string            `json:"planId" label:"软件方案编号"`
	Revision         string            `json:"revision" label:"方案修订"`
	Action           string            `json:"action" enum:"install,existing,recheck" label:"本次实际操作"`
	Host             string            `json:"host" label:"主机名"`
	NodeID           string            `json:"nodeId" label:"执行节点编号"`
	Maintenance      bool              `json:"maintenance" label:"主机维护中"`
	LocalOnly        bool              `json:"localOnly" label:"仅限本机使用"`
	User             string            `json:"user" label:"执行账号"`
	PreviousStackID  string            `json:"previousStackId,omitempty" label:"原堆栈编号"`
	StageRoot        string            `json:"stageRoot,omitempty" label:"暂存根目录"`
	Media            *FoundationMedia  `json:"media,omitempty" label:"适用安装介质"`
	Parameters       map[string]string `json:"parameters" required:"true" label:"包含默认值的普通参数"`
}

const Reuse = "reuse"

func (d FoundationDeclaration) Validate() error {
	if !validName(d.Instance) || !validName(d.Template) || !contract.ValidVersion(d.Version) {
		return ops.BasicInvalid("请填写有效的方案名称、版本与实例名称")
	}
	switch d.Action {
	case Reuse:
		if d.Host != "" || len(d.Parameters) > 0 {
			return ops.BasicInvalid("复用时沿用已登记的主机和参数，请移除覆盖值")
		}
	case Install, Existing:
		if !validName(d.Host) || strings.Contains(d.Host, ",") {
			return ops.BasicInvalid("请选择一台已接入的执行节点")
		}
		for k, v := range d.Parameters {
			if reserved(k) || !validName(k) || !plain(v) {
				return ops.BasicInvalid("只允许普通参数，不能传入凭据或系统内置字段")
			}
		}
	default:
		return ops.BasicInvalid("请选择安装、接入或复用")
	}
	return nil
}

func (d FoundationDeclaration) lookup(ctx context.Context, tx *sql.Tx, env string) (FoundationPlan, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT f.template_id FROM deploy_foundations f`+versions+
		` WHERE f.environment_id=$1 AND f.archived_at IS NULL AND i.name=$2 AND i.version=$3`, env, d.Template, d.Version).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return FoundationPlan{}, ops.BasicInvalid("本环境没有这个软件版本，请在基础软件里启用或新增方案")
	}
	if err != nil {
		return FoundationPlan{}, err
	}
	return Plan(ctx, tx, env, id)
}

func canonical(fields []contract.TemplateParam, inputs map[string]string) (map[string]string, error) {
	raw := make(map[string]json.RawMessage, len(inputs))
	for key, value := range inputs {
		raw[key], _ = json.Marshal(value)
	}
	var issues httpx.FieldErrors
	values := contract.ResolveStackParameters(&issues, fields, raw)
	return values, issues.ReleaseError()
}

// A repeated installation is reduced to a read-only check only if the
// original inputs still agree. A failed run must resume on its own stack.
func (d FoundationDeclaration) request(ctx context.Context, tx *sql.Tx, env string, p FoundationPlan) (FoundationStart, error) {
	start := FoundationStart{Action: d.Action, PlanID: p.ID, Name: d.Instance, Host: d.Host, Parameters: d.Parameters}
	var plan, stack, source string
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT a.template_id,a.stack_id,a.source,s.parameters
 FROM deploy_foundation_instances a JOIN deploy_stacks s ON (s.environment_id,s.id)=(a.environment_id,a.origin_stack_id)
 WHERE a.environment_id=$1 AND a.name=$2 AND a.archived_at IS NULL`, env, d.Instance).Scan(&plan, &stack, &source, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		if d.Action == Reuse {
			return start, ops.BasicInvalid("实例尚未登记，请先安装或接入已有服务")
		}
		return start, nil
	}
	if err != nil {
		return start, err
	}
	if plan != p.ID {
		return start, httpx.ReleaseConflict("同名实例使用了其他方案或版本，请核对软件和实例名称")
	}
	if d.Action != Reuse {
		var original map[string]string
		if err := json.Unmarshal(raw, &original); err != nil {
			return start, err
		}
		fields := p.InstallInputs
		if d.Action == Existing {
			fields = p.CheckInputs
		}
		requested, err := canonical(fields, d.Parameters)
		if err != nil {
			return start, err
		}
		requested[HostParam] = d.Host
		delete(original, InstanceParam)
		if d.Action != source || !maps.Equal(requested, original) {
			return start, httpx.ReleaseConflict("同名实例的来源、节点或参数不同，不能覆盖。请核对后选择复用或换用其他名称")
		}
	}
	instances, err := Instances(ctx, tx, env, stack)
	if err != nil {
		return start, err
	}
	if len(instances) != 1 || instances[0].CheckedAt == "" {
		return start, httpx.ReleaseConflict("实例上次检查尚未通过，请先处理原部署记录或重新检查")
	}
	return FoundationStart{PlanID: p.ID, Action: Recheck, PreviousStackID: stack}, nil
}

// ClaimSet belongs to one review, never to the process. Launch.Bind repeats
// the live checks under the deployment model lock before writing a stack.
type ClaimSet map[string]bool

func (d FoundationDeclaration) Resolve(ctx context.Context, tx *sql.Tx, env string, claims ClaimSet) (*Launch, FoundationTarget, error) {
	var out FoundationTarget
	if err := d.Validate(); err != nil {
		return nil, out, err
	}
	plan, err := d.lookup(ctx, tx, env)
	if err != nil {
		return nil, out, err
	}
	in, err := d.request(ctx, tx, env, plan)
	if err != nil {
		return nil, out, err
	}
	a, err := resolve(ctx, tx, env, plan, in)
	if err != nil {
		return nil, out, err
	}
	node, err := a.checkedNode(ctx, tx, env, plan)
	if err != nil {
		return nil, out, err
	}
	out = FoundationTarget{PlanID: plan.ID, Revision: a.Revision, Action: a.source, Host: a.host, NodeID: node, LocalOnly: plan.LocalOnly, User: plan.CheckUser, PreviousStackID: a.previous}
	fields := plan.CheckInputs
	if in.Action == Install {
		fields = plan.InstallInputs
		out.User = plan.InstallUser
	}
	if m := a.Installation; m != nil {
		out.StageRoot = m.platform.Root
		out.Media = &m.FoundationMedia
	}
	values := maps.Clone(a.Parameters)
	delete(values, HostParam)
	delete(values, InstanceParam)
	var issues httpx.FieldErrors
	out.Parameters = contract.ResolveStackParameters(&issues, fields, values)
	if issues.Any() {
		return nil, out, issues.ReleaseError()
	}
	endpoint, err := connection(plan, node, out.Parameters)
	if err != nil {
		return nil, out, err
	}
	dir := out.Parameters["SERVICE_DIR"]
	if in.Action != Recheck {
		if err := unclaimed(ctx, tx, env, d.Instance, endpoint, node, dir); err != nil {
			return nil, out, err
		}
	}
	keys := []string{"name:" + d.Instance, "endpoint:" + endpoint}
	if dir != "" {
		keys = append(keys, "dir:"+node+":"+dir)
	}
	for _, key := range keys {
		if claims[key] {
			return nil, out, httpx.ReleaseConflict("本次编排有重复的实例名称、连接目标或实例目录，请让多个步骤依赖同一项软件")
		}
	}
	for _, key := range keys {
		claims[key] = true
	}
	err = tx.QueryRowContext(ctx, `SELECT e.name,e.environment_class,coalesce(h.lifecycle='maintenance',false)
 FROM env_environments e JOIN node_agents n ON n.environment_id=e.id
 LEFT JOIN cmdb_hosts h ON (h.environment_id,h.id)=(n.environment_id,n.host_asset_id) AND h.deleted_at IS NULL
 WHERE e.id=$1 AND e.deleted_at IS NULL AND n.id=$2 FOR SHARE OF e`, env, node).Scan(&out.EnvironmentName, &out.EnvironmentClass, &out.Maintenance)
	return a, out, err
}
