package region

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// API 提供区域规则接口。
type API struct{ envapi.API }

const missing = "区域规则不存在"

type ReclassifyRequest struct {
	PreviewID string `json:"previewId" label:"预览编号" required:"true" desc:"只接受预览返回的编号，归属变化后需重新预览"`
}

// ReclassifyReport 是按规则重新归类的结果，预览和应用算法一样。
type ReclassifyReport struct {
	PreviewID    string           `json:"previewId,omitempty" label:"预览编号" desc:"应用时提交"`
	TotalHosts   int              `json:"totalHosts" label:"检查的主机数"`
	MatchedHosts int              `json:"matchedHosts" label:"命中规则的主机数"`
	Items        []ReclassifyItem `json:"items" label:"归属会变的主机" required:"true"`
}

// ReclassifyItem 是一台归属会变的主机。
type ReclassifyItem struct {
	HostID   string     `json:"hostId" label:"主机编号"`
	HostName string     `json:"hostName" label:"主机名"`
	Address  string     `json:"address" label:"IP 地址"`
	RuleName string     `json:"ruleName" label:"命中的规则"`
	Before   PlaceNames `json:"before" label:"原来的归属"`
	After    PlaceNames `json:"after" label:"归类后的归属"`
}

// PlaceNames 是归属的名称，没有归到的为空。
type PlaceNames struct {
	Region       string `json:"region" label:"区域"`
	SecurityZone string `json:"securityZone" label:"安全域"`
	TopologyNode string `json:"topologyNode" label:"业务节点" desc:"从最上层写起"`
}

func init() {
	c := envapi.NewContract("cmdb_region_rules", RegionRule{}, RegionRuleList{}, RegionRuleInput{}, ReclassifyRequest{}, ReclassifyReport{})
	c.Register()
}

// Register 注册区域规则接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/region-rules"
	a.Handle(m, http.MethodGet, base, perm.PermCMDBAssetRead, "查询区域规则", a.list, nil, RegionRuleList{})
	a.Handle(m, http.MethodPost, base, perm.PermCMDBRegionWrite, "新建区域规则", a.create, RegionRuleInput{}, RegionRule{})
	a.Handle(m, http.MethodPut, base+"/{id}", perm.PermCMDBRegionWrite, "修改区域规则", a.update, RegionRuleInput{}, RegionRule{})
	a.Handle(m, http.MethodDelete, base+"/{id}", perm.PermCMDBRegionWrite, "删除区域规则（已经归好的主机不变）", a.remove, nil, nil)
	a.Handle(m, http.MethodPost, base+"/reclassify/preview", perm.PermCMDBRegionWrite, "预览按规则重新归类全部主机", a.preview, nil, ReclassifyReport{})
	a.Handle(m, http.MethodPost, base+"/reclassify/apply", perm.PermCMDBRegionWrite, "按规则重新归类全部主机，人工定过的归属不变", a.apply, ReclassifyRequest{}, ReclassifyReport{})
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	rules, err := Rules(r.Context(), scope.DB, false)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, RegionRuleList{Items: rules})
}

func (a API) create(w http.ResponseWriter, r *http.Request) {
	a.save(w, r, http.StatusCreated, store.UID(), `INSERT INTO cmdb_region_rules(id,name,priority,enabled,cidrs,hostname_patterns,labels,
 region_id,zone_id,topology_node_id,description,updated_by) VALUES($1,$2,$3,$4,$5,$6,$7,nullif($8,''),nullif($9,''),nullif($10,''),$11,$12) RETURNING `+columns,
		"cmdb.region_rule.create")
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	a.save(w, r, http.StatusOK, r.PathValue("id"), `UPDATE cmdb_region_rules SET name=$2,priority=$3,enabled=$4,cidrs=$5,hostname_patterns=$6,labels=$7,
 region_id=nullif($8,''),zone_id=nullif($9,''),topology_node_id=nullif($10,''),description=$11,updated_by=$12,updated_at=now() WHERE id=$1 RETURNING `+columns,
		"cmdb.region_rule.update")
}

func (a API) save(w http.ResponseWriter, r *http.Request, status int, id, statement, action string) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in RegionRuleInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	ctx, rule := r.Context(), RegionRule{}
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		if err := in.check(); err != nil {
			return err
		}
		if err := in.checkTargets(ctx, tx); err != nil {
			return err
		}
		labels, err := json.Marshal(in.Labels)
		if err != nil {
			return err
		}
		if err = rule.scan(tx.QueryRowContext(ctx, statement, id, in.Name, in.Priority, in.Enabled, pq.Array(in.CIDRs), pq.Array(in.HostnamePatterns),
			labels, in.RegionID, in.SecurityZoneID, in.TopologyNodeID, in.Description, scope.Actor.ID)); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, id, map[string]any{"name": rule.Name})
	}) {
		httpx.WriteJSON(w, status, rule)
	}
}

// checkTargets 检查要归到的地方都存在。只填了安全域时补上它所在的区域。
func (in *RegionRuleInput) checkTargets(ctx context.Context, tx *sql.Tx) error {
	master, err := masterdata.Load(ctx, tx)
	if err != nil {
		return err
	}
	at, err := master.Locate(strings.TrimSpace(in.RegionID), strings.TrimSpace(in.SecurityZoneID), "regionId", "securityZoneId")
	if err != nil {
		return err
	}
	in.RegionID, in.SecurityZoneID, in.TopologyNodeID = at.RegionID, at.ZoneID, strings.TrimSpace(in.TopologyNodeID)
	if in.TopologyNodeID == "" {
		return nil
	}
	tree, err := topology.Load(ctx, tx)
	if _, ok := tree[in.TopologyNodeID]; err == nil && !ok {
		return httpx.OneField("topologyNodeId", "业务节点不存在，请刷新后重新选择")
	}
	return err
}

func (a API) remove(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx, `DELETE FROM cmdb_region_rules WHERE id=$1 RETURNING name`, id).Scan(&name); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.region_rule.delete", id, map[string]any{"name": name})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}

func (a API) preview(w http.ResponseWriter, r *http.Request) { a.reclassify(w, r, false) }

func (a API) apply(w http.ResponseWriter, r *http.Request) { a.reclassify(w, r, true) }

func (a API) reclassify(w http.ResponseWriter, r *http.Request, save bool) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in ReclassifyRequest
	if save {
		if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
			return
		}
		if in.PreviewID == "" {
			envapi.Fail(w, httpx.OneField("previewId", "请先预览重新归类的结果"), missing)
			return
		}
	}
	ctx := r.Context()
	var report ReclassifyReport
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		out, err := classify(ctx, tx, scope.Env, nil)
		if err != nil {
			return err
		}
		if report, err = describe(ctx, tx, out); err != nil {
			return err
		}
		// 除了展示的名称，核对归属和规则编号，不能把同名重建的对象当成原对象。
		refs := make([][7]string, len(out.moved))
		for i, m := range out.moved {
			refs[i] = [7]string{m.rule.ID, m.at.RegionID, m.at.SecurityZoneID, m.at.TopologyNodeID, m.to.RegionID, m.to.SecurityZoneID, m.to.TopologyNodeID}
		}
		data, err := json.Marshal([]any{scope.Env, scope.Actor.ID, report, refs})
		if err != nil {
			return err
		}
		id := store.TokenDigest(string(data))
		if !save {
			report.PreviewID = id
			return nil
		}
		if in.PreviewID != id {
			return httpx.ReleaseConflict("归类结果已改变，请重新预览")
		}
		if err = out.apply(ctx, tx, true); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.region_rule.reclassify", "", map[string]any{"updated": len(out.moved)})
	}) {
		httpx.WriteJSON(w, http.StatusOK, report)
	}
}

func describe(ctx context.Context, tx *sql.Tx, out outcome) (ReclassifyReport, error) {
	report := ReclassifyReport{TotalHosts: out.total, MatchedHosts: out.matched, Items: make([]ReclassifyItem, len(out.moved))}
	master, err := masterdata.Load(ctx, tx)
	if err != nil {
		return report, err
	}
	tree, err := topology.Load(ctx, tx)
	for i, m := range out.moved {
		report.Items[i] = ReclassifyItem{HostID: m.id, HostName: m.subject.name, Address: m.address, RuleName: m.rule.Name, Before: m.at.Names(master, tree), After: m.to.Names(master, tree)}
	}
	return report, err
}

// Names 把归属编号换成区域、安全域和业务节点的完整名称，供预览和审计共用。
func (p Placement) Names(master masterdata.Data, tree topology.Directory) PlaceNames {
	out := PlaceNames{TopologyNode: tree.Label(p.TopologyNodeID)}
	if region := master.Find(masterdata.Region, p.RegionID); region != nil {
		out.Region = region.Name
	}
	if zone := master.Find(masterdata.Zone, p.SecurityZoneID); zone != nil {
		out.SecurityZone = zone.Name
	}
	return out
}
