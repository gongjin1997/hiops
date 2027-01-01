package flow

import (
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// FlowStepBinding supplies one step's inputs for this run only.
type FlowStepBinding struct {
	DeliveryProjectID *string  `json:"deliveryProjectId,omitempty" label:"本次等待验收的交付工程编号" minLength:"1" maxLength:"128"`
	ArtifactID        *string  `json:"artifactId,omitempty" label:"覆盖制品编号" minLength:"1" maxLength:"128"`
	ConfigVersionID   *string  `json:"configVersionId,omitempty" label:"覆盖配置版本编号" minLength:"1" maxLength:"128"`
	NodeIDs           []string `json:"nodeIds,omitempty" label:"覆盖目标节点编号列表" desc:"最多绑定 1000 个节点"`
}

func normalizeBindings(fe *httpx.FieldErrors, bindings map[string]FlowStepBinding) {
	if len(bindings) > 100 {
		fe.Add("bindings", "参数绑定数量不能超过 100 项")
		return
	}
	for _, key := range slices.Sorted(maps.Keys(bindings)) {
		if !httpx.ValidSlug(key) {
			fe.Add("bindings", "绑定需要有效的步骤标识")
			continue
		}
		v := bindings[key]
		prefix := "bindings." + key
		deploy := v.ArtifactID != nil || v.ConfigVersionID != nil || v.NodeIDs != nil
		if v.DeliveryProjectID != nil {
			*v.DeliveryProjectID = strings.TrimSpace(*v.DeliveryProjectID)
			if deploy {
				fe.Add(prefix, "交付工程与软件发布参数不能用于同一步骤")
			} else if !httpx.ValidText(*v.DeliveryProjectID, 128) {
				fe.Add(prefix+".deliveryProjectId", chooseProject)
			}
			continue
		}
		if !deploy {
			fe.Add(prefix, "请指定交付工程或至少一个软件发布参数")
			continue
		}
		if v.ArtifactID != nil {
			trimmed := strings.TrimSpace(*v.ArtifactID)
			*v.ArtifactID = trimmed
			if !httpx.ValidText(trimmed, 128) {
				fe.Add(prefix+".artifactId", "请选择要发布的制品")
			}
		}
		if v.ConfigVersionID != nil {
			trimmed := strings.TrimSpace(*v.ConfigVersionID)
			*v.ConfigVersionID = trimmed
			if !httpx.ValidText(trimmed, 128) {
				fe.Add(prefix+".configVersionId", "请选择配置版本")
			}
		}
		if v.NodeIDs != nil {
			nodes := make([]string, 0, len(v.NodeIDs))
			for _, id := range v.NodeIDs {
				if id = strings.TrimSpace(id); id != "" {
					nodes = append(nodes, id)
				}
			}
			sort.Strings(nodes)
			nodes = slices.Compact(nodes)
			v.NodeIDs = nodes
			bindings[key] = v
			if len(nodes) == 0 || len(nodes) > release.MaxReleaseNodes {
				fe.Add(prefix+".nodeIds", "每个步骤需绑定 1 至 "+strconv.Itoa(release.MaxReleaseNodes)+" 个节点")
			} else {
				for _, id := range nodes {
					if !httpx.ValidText(id, 128) {
						fe.Add(prefix+".nodeIds", "节点标识无效："+id)
						break
					}
				}
			}
		}
	}
}

func hasDeployOverrides(bindings map[string]FlowStepBinding) bool {
	for _, b := range bindings {
		if b.DeliveryProjectID == nil {
			return true
		}
	}
	return false
}

const chooseProject = "请选择当前环境可用的交付工程"

func bindScheduledTemplate(raw []byte, bindings map[string]FlowStepBinding) (FlowTemplateSpec, error) {
	spec, err := bindFlowTemplate(raw, bindings)
	// Schedules can only change the selected template, not its declared step kinds.
	for _, step := range spec.Steps {
		if step.Kind == "foundation" {
			return spec, httpx.ReleaseField("templateId", "这份编排含基础软件，请在编排流程中预演并启动")
		}
		if step.Kind != "deploy" && step.Kind != "checkpoint" {
			return spec, httpx.ReleaseField("templateId", "定时任务只支持部署步骤和人工确认点")
		}
	}
	return spec, err
}

// Bind a fresh copy of the selected revision. Project choices belong to run
// steps, never to a template or a scheduled snapshot.
func bindFlowTemplate(raw []byte, bindings map[string]FlowStepBinding) (FlowTemplateSpec, error) {
	var spec FlowTemplateSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, err
	}
	var fe httpx.FieldErrors
	known := make(map[string]bool, len(spec.Steps))
	for i := range spec.Steps {
		node := &spec.Steps[i]
		known[node.Key] = true
		b, exists := bindings[node.Key]
		prefix := "bindings." + node.Key
		if node.Kind == "wait_acceptance" {
			if b.DeliveryProjectID == nil {
				fe.Add(prefix+".deliveryProjectId", chooseProject)
			}
			continue
		}
		if !exists {
			continue
		}
		if node.Kind != "deploy" || node.Release == nil || b.DeliveryProjectID != nil {
			fe.Add(prefix, "参数与所选步骤类型不符")
			continue
		}
		if b.ArtifactID != nil {
			node.Release.ArtifactID = *b.ArtifactID
		}
		if b.ConfigVersionID != nil {
			node.Release.ConfigVersionID = *b.ConfigVersionID
		}
		if b.NodeIDs != nil {
			node.Release.NodeIDs = b.NodeIDs
		}
	}
	for _, key := range slices.Sorted(maps.Keys(bindings)) {
		if !known[key] {
			fe.Add("bindings."+key, "所选修订没有此步骤")
		}
	}
	if fe.Any() {
		return spec, fe.ReleaseError()
	}
	err := spec.Normalize()
	return spec, err
}

func checkDeliveryProjects(r *http.Request, tx *sql.Tx, env string, a httpx.Actor, spec FlowTemplateSpec, bindings map[string]FlowStepBinding) error {
	var ids []string
	for _, step := range spec.Steps {
		if id := bindings[step.Key].DeliveryProjectID; id != nil {
			ids = append(ids, *id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ctx := r.Context()
	// Recheck current privileges after the project lock. Hold the owning
	// identity and membership until the run with its bindings has been written.
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, a.ID).Scan(&admin); err != nil {
		return err
	}
	var one int
	if !admin {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE`, env, a.ID).Scan(&one); err != nil {
			return err
		}
	}
	for _, permission := range []string{perm.PermFlowWorkflowExecute, perm.PermDeliveryProjectRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: a.ID, Permission: permission, ScopeType: perm.ScopeEnvironment, EnvID: env})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return &httpx.ReleaseError{Status: 403, Message: "当前成员级别无此操作权限"}
		}
	}
	if err := token.Recheck(r, tx, a.ID); err != nil {
		return err
	}

	// Check all referenced projects under one lock order. Return field paths
	// without exposing IDs or distinguishing a foreign project from a missing one.
	found := make(map[string]bool, len(ids))
	if err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		found[id] = true
		return nil
	}, `SELECT id FROM delivery_v2_projects WHERE environment_id=$1 AND id=ANY($2::text[]) AND status<>'abandoned' ORDER BY id FOR SHARE`, env, pq.Array(ids)); err != nil {
		return err
	}
	var fe httpx.FieldErrors
	for _, step := range spec.Steps {
		if id := bindings[step.Key].DeliveryProjectID; id != nil && !found[*id] {
			fe.Add("bindings."+step.Key+".deliveryProjectId", chooseProject)
		}
	}
	return fe.ReleaseError()
}
