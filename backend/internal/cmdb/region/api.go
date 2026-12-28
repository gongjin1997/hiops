package region

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/envapi"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// API 提供区域规则接口。
type API struct{ envapi.API }

const missingRule = "区域规则不存在"

// ReclassifyRequest 省略预览编号时只预览，确认时传回原来的范围和预览编号。
type ReclassifyRequest struct {
	PreviewID     string   `json:"previewId,omitempty" label:"预览编号" desc:"确认时带回，归属或主机修订号有变化时整批不写" maxLength:"64"`
	HostIDs       []string `json:"hostIds,omitempty" label:"主机编号" desc:"省略时检查当前环境所有未退役主机，空数组表示没有选中主机"`
	IncludeManual bool     `json:"includeManual,omitempty" label:"覆盖人工维护字段" desc:"是否覆盖已有人工维护标记的区域、安全域和业务拓扑字段"`
}

func init() {
	c := envapi.NewContract("cmdb_region_rules_v1", RegionRuleInput{}, RegionRule{}, ReclassifyRequest{}, ReclassifyReport{})
	_, props := c.Schema("RegionRuleInput")
	for field, kind := range map[string]string{"id": "string", "priority": "integer", "enabled": "boolean"} {
		props[field].(map[string]any)["type"] = []string{kind, "null"}
	}
	const base = "/environments/{environment}/region-rules"
	c.Ops["POST "+base] = openapi.OperationOverride{
		SuccessStatus: "201", RequestSchema: "RegionRuleInput", ResponseSchema: "RegionRule",
		Description: "在当前环境新建主机区域自动归类规则；至少需配置网段 CIDR、主机名通配符或标签条件中的一项，以及目标区域、目标安全域或目标业务拓扑节点中的一项。优先级省略、为 null 或为 0 时默认 100，启用状态省略或为 null 时默认 true。",
	}
	c.Ops["PUT "+base+"/{ruleId}"] = openapi.OperationOverride{
		SuccessStatus: "200", RequestSchema: "RegionRuleInput", ResponseSchema: "RegionRule",
		Description: "按路径参数 {ruleId} 更新当前环境已有区域自动归类规则，保留原创建人与创建时间；至少需配置一项匹配条件与一项归类目标。优先级省略、为 null 或为 0 时默认 100，启用状态省略或为 null 时默认 true。",
	}
	c.Ops["POST "+base+"/reclassify"] = openapi.OperationOverride{
		RequestSchema: "ReclassifyRequest", RequestBodyOptional: true, ResponseSchema: "ReclassifyReport",
		Description: "不带 previewId 时仅预览。确认时带回编号，结果已变则返回 409 并整批取消。",
	}
	c.Register()
}

// Register 注册区域规则接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/region-rules"
	a.Handle(m, http.MethodGet, base, perm.PermCMDBAssetRead, "查询区域自动归类规则列表", a.list, nil, nil)
	a.Handle(m, http.MethodPost, base, perm.PermCMDBRegionWrite, "新建区域自动归类规则", a.create, RegionRuleInput{}, RegionRule{})
	a.Handle(m, http.MethodPut, base+"/{ruleId}", perm.PermCMDBRegionWrite, "更新区域自动归类规则", a.update, RegionRuleInput{}, RegionRule{})
	a.Handle(m, http.MethodDelete, base+"/{ruleId}", perm.PermCMDBRegionWrite, "删除区域自动归类规则", a.remove, nil, nil)
	a.Handle(m, http.MethodPost, base+"/reclassify", perm.PermCMDBRegionWrite, "预览或确认主机重新归类", a.reclassify, ReclassifyRequest{}, ReclassifyReport{})
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	rules, err := Rules(r.Context(), scope.DB, scope.Env, false)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": rules})
}

// checkTargets 在目录锁内核对业务拓扑和资源分组。
func (r *RegionRule) checkTargets(ctx context.Context, tx *sql.Tx, scope envapi.Scope) error {
	var fields httpx.FieldErrors
	if r.TargetTopologyNode != "" {
		found, err := topology.Exists(ctx, tx, scope.App, r.TargetTopologyNode)
		if err != nil {
			return err
		}
		if !found {
			fields.Add("targetTopologyNode", "业务节点不存在")
		}
	}
	if r.TargetRegion == "" && r.TargetSecurityZone == "" {
		return fields.Err()
	}
	master, err := masterdata.Load(ctx, tx)
	if err != nil {
		return err
	}
	for _, target := range []struct {
		field, label, level string
		value               *string
	}{
		{"targetRegion", "目标区域", masterdata.Region, &r.TargetRegion},
		{"targetSecurityZone", "目标安全域", masterdata.Zone, &r.TargetSecurityZone},
	} {
		if *target.value == "" {
			continue
		}
		if node := master.Find(target.level, *target.value); node != nil {
			*target.value = node.ID
		} else {
			fields.Add(target.field, target.label+"在基础数据中不存在或不唯一")
		}
	}
	if zone := master[masterdata.Zone][r.TargetSecurityZone]; zone != nil && zone.ParentID != "" && r.TargetRegion != "" && master[masterdata.Region][r.TargetRegion] != nil && zone.ParentID != r.TargetRegion {
		fields.Add("targetSecurityZone", "安全域不在所选区域里")
	}
	return fields.Err()
}

const insertRule = `INSERT INTO cmdb_region_rules(id,environment_id,name,priority,enabled,cidrs,hostname_patterns,labels,
 target_region,target_security_zone,target_topology_node,description,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13) RETURNING ` + columns

const updateRule = `UPDATE cmdb_region_rules SET name=$3,priority=$4,enabled=$5,cidrs=$6,hostname_patterns=$7,labels=$8,
 target_region=$9,target_security_zone=$10,target_topology_node=$11,description=$12,updated_by=$13,updated_at=now()
 WHERE environment_id=$2 AND id=$1 RETURNING ` + columns

func (a API) create(w http.ResponseWriter, r *http.Request) {
	a.save(w, r, insertRule, "cmdb.region_rule.create", http.StatusCreated)
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	if id := r.PathValue("ruleId"); strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\x00\r\n") {
		httpx.FailField(w, "ruleId", "规则编号无效")
		return
	}
	a.save(w, r, updateRule, "cmdb.region_rule.update", http.StatusOK)
}

func (a API) save(w http.ResponseWriter, r *http.Request, statement, action string, status int) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	rule, ok := readRule(w, r)
	if !ok {
		return
	}
	if id := r.PathValue("ruleId"); id != "" {
		rule.ID = id // 修改时以地址里的编号为准
	} else if rule.ID == "" {
		rule.ID = "rr_" + store.UID()[:16]
	}
	ctx := r.Context()
	if scope.Write(w, r, missingRule, func(tx *sql.Tx) error {
		if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBRegionWrite); err != nil {
			return err
		}
		if err := rule.checkTargets(ctx, tx, scope); err != nil {
			return err
		}
		cidrs, _ := json.Marshal(rule.CIDRs)
		patterns, _ := json.Marshal(rule.HostnamePatterns)
		labels, _ := json.Marshal(rule.Labels)
		err := rule.scan(tx.QueryRowContext(ctx, statement, rule.ID, scope.Env, rule.Name, rule.Priority, *rule.Enabled,
			cidrs, patterns, labels, rule.TargetRegion, rule.TargetSecurityZone, rule.TargetTopologyNode, rule.Description, scope.Actor.ID))
		var duplicate *pq.Error
		if errors.As(err, &duplicate) && duplicate.Code == "23505" {
			return httpx.Reject(http.StatusConflict, "规则编号已存在")
		}
		if err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, rule.ID, map[string]any{"name": rule.Name})
	}) {
		httpx.WriteJSON(w, status, rule)
	}
}

func (a API) remove(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id, ctx := r.PathValue("ruleId"), r.Context()
	if scope.Write(w, r, missingRule, func(tx *sql.Tx) error {
		if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBRegionWrite); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRowContext(ctx, `DELETE FROM cmdb_region_rules WHERE environment_id=$1 AND id=$2 RETURNING name`, scope.Env, id).Scan(&name); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.region_rule.delete", id, map[string]any{"name": name})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}

// readScope 读重新归类的范围。请求写错时拒绝，不能当成“全部主机”。
func readScope(w http.ResponseWriter, r *http.Request) (ReclassifyRequest, bool) {
	var in ReclassifyRequest
	body, ok := httpx.ReadJSONObject(w, r, 256<<10, true)
	if !ok {
		return in, false
	}
	if raw, ok := body.Value("hostIds"); body.Has("hostIds") && (!ok || json.Unmarshal(raw, &in.HostIDs) != nil) {
		body.Reject("hostIds", "主机编号列表须为字符串数组")
	}
	if raw, ok := body.Value("includeManual"); body.Has("includeManual") && (!ok || json.Unmarshal(raw, &in.IncludeManual) != nil) {
		body.Reject("includeManual", "是否覆盖须为布尔值")
	}
	in.PreviewID, _ = body.Text("previewId", "预览编号须为字符串")
	if body.Has("previewId") && len(in.PreviewID) != sha256.Size*2 && !body.Bad("previewId") {
		body.Reject("previewId", "预览编号无效，请重新预览")
	}
	body.Only("hostIds", "includeManual", "previewId")
	return in, body.OK(w)
}

func (a API) reclassify(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	in, ok := readScope(w, r)
	if !ok {
		return
	}
	preview := in.PreviewID == ""
	ctx := r.Context()
	var report ReclassifyReport
	if !scope.Write(w, r, "环境不可用", func(tx *sql.Tx) error {
		if !preview {
			if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBRegionWrite); err != nil {
				return err
			}
		}
		rules, err := Rules(ctx, tx, scope.Env, true)
		if err != nil {
			return err
		}
		master, err := masterdata.Load(ctx, tx)
		if err != nil {
			return err
		}
		order := "id"
		if !preview {
			order += " FOR UPDATE"
		}
		hosts, err := catalog.HostRows(ctx, tx, scope.App, in.HostIDs, order)
		if err != nil {
			return err
		}
		var moved []catalog.Doc
		report, moved = Reclassify(hosts, rules, master, in.IncludeManual, time.Now().UTC())
		if len(moved) > 0 {
			if report.Names, err = names(ctx, tx, scope, report, master); err != nil {
				return err
			}
			// 只核对会修改的主机。未命中的主机变化不影响确认。
			hash := sha256.New()
			if err = json.NewEncoder(hash).Encode([]any{scope.Env, scope.App, scope.Actor.ID, in.HostIDs, in.IncludeManual, report.Items, report.Names}); err != nil {
				return err
			}
			report.PreviewID = hex.EncodeToString(hash.Sum(nil))
		}
		if preview {
			return nil
		}
		if report.PreviewID != in.PreviewID {
			return httpx.ReleaseConflict("预览后归类结果已变化，本次没有修改主机。请重新预览")
		}
		report.PreviewID = ""
		for _, host := range moved {
			if err = catalog.SaveHost(ctx, tx, scope.Actor.ID, host); err != nil {
				return err
			}
		}
		return scope.Audit(ctx, tx, "cmdb.region_rule.reclassify", "", map[string]any{"updated": report.UpdatedHosts, "includeManual": in.IncludeManual})
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

// names 给出报告里用到的区域、安全域、业务节点的名称。
func names(ctx context.Context, tx *sql.Tx, scope envapi.Scope, report ReclassifyReport, master masterdata.Data) (map[string]string, error) {
	nodes, err := topology.Load(ctx, tx, scope.App)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, item := range report.Items {
		for _, side := range []map[string]string{item.Before, item.After} {
			for field, level := range map[string]string{"region_id": masterdata.Region, "security_zone_id": masterdata.Zone} {
				if node := master[level][side[field]]; node != nil {
					out[node.ID] = node.Name
				}
			}
			if node, ok := nodes[side["topology_node"]]; ok {
				out[side["topology_node"]] = node.Name
			}
		}
	}
	return out, nil
}
