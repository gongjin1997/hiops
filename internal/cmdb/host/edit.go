package host

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/region"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
)

// belonging 是要把主机放到哪里。nil 表示不动，空串表示清空。
type belonging struct{ region, zone, node *string }

func readBelonging(body *httpx.JSONObject) belonging {
	return belonging{
		region: readReference(body, "regionId", "区域标识"),
		zone:   readReference(body, "securityZoneId", "安全域标识"),
		node:   readReference(body, "topologyNodeId", "业务节点编号"),
	}
}

// placement 是对过基础数据和业务拓扑的归属，可以直接写到主机上。
type placement struct {
	belonging
	places
	regionFields, zoneFields map[string]any
	zoneNode                 *catalog.MasterDataNode
	nodeID                   string
}

// places 是基础数据和业务拓扑，用来核对归属。
type places struct {
	master   catalog.MasterData
	topology topology.Directory
	rules    []region.RegionRule
}

func loadPlaces(ctx context.Context, q catalog.Reader, scope catalog.Scope) (p places, err error) {
	if p.master, err = catalog.LoadMasterData(ctx, q, scope.App); err == nil {
		p.topology, err = topology.Load(ctx, q, scope.Env, scope.App)
	}
	return p, err
}

// 规则和基础数据在一次修改内保持一致。导出和下载模板不需要读取规则。
func (p places) classify(host catalog.Doc, now time.Time) {
	if len(p.rules) == 0 {
		return
	}
	if rule := region.Match(p.rules, region.ExtractHostMatchInput(host)); rule != nil {
		rule.Apply(host, p.master, now)
	}
}

func (b belonging) resolve(in places) (placement, error) {
	p := placement{belonging: b, places: in}
	var fields httpx.FieldErrors
	var region *catalog.MasterDataNode
	if b.region != nil && *b.region != "" {
		if region = p.master.Find(catalog.LevelRegion, *b.region); region != nil {
			p.regionFields = p.master.RegionFields(region)
		} else if p.master.Has(catalog.LevelRegion) {
			fields.Add("regionId", "区域在基础数据中不存在")
		} else {
			p.regionFields = map[string]any{"region_code": *b.region}
		}
	}
	if b.zone != nil && *b.zone != "" {
		p.zoneNode = p.master.Find(catalog.LevelZone, *b.zone)
		if p.zoneNode == nil && region != nil {
			p.zoneNode = p.master.FindIn(region.SourceID, *b.zone)
		}
		switch {
		case p.zoneNode == nil && p.master.Has(catalog.LevelZone):
			fields.Add("securityZoneId", "安全域在基础数据中不存在")
		case p.zoneNode == nil:
			p.zoneFields = map[string]any{"group_id": *b.zone, "security_area": *b.zone}
		case region != nil && p.zoneNode.RegionID != "" && p.zoneNode.RegionID != region.SourceID:
			fields.Add("securityZoneId", "安全域不在所选区域里")
		default:
			p.zoneFields = p.master.ZoneFields(p.zoneNode)
		}
	}
	if b.node != nil && *b.node != "" {
		if node, ok := p.topology.Find(*b.node); ok {
			p.nodeID = node.ID
		} else {
			fields.Add("topologyNodeId", "业务节点不存在")
		}
	}
	if fields.Any() {
		return p, &fields
	}
	return p, nil
}

// put 把主机放到指定的地方，记成人工填的。区域和安全域要对得上：只给了安全域时区域跟着走，
// 换了区域、原来的安全域不在里面时把安全域清掉。
func (p placement) put(host catalog.Doc, now time.Time) {
	replace := func(keys []string, values map[string]any) {
		for _, key := range keys {
			delete(host, key)
		}
		catalog.ForgetHostFieldSources(host, keys)
		maps.Copy(host, values)
		catalog.RecordHostFieldSources(host, slices.Collect(maps.Keys(values)), catalog.FieldSourceManual, now)
	}
	if p.region != nil {
		replace(catalog.RegionKeys, p.regionFields)
		old := p.master.Find(catalog.LevelZone, cmp.Or(host.Str("security_area_id"), host.Str("group_id")))
		if p.zone == nil && old != nil && *p.region != "" && old.RegionID != host.Str("region_id") {
			replace(catalog.ZoneKeys, nil)
		}
	}
	if p.zone != nil {
		replace(catalog.ZoneKeys, p.zoneFields)
		if p.zoneNode != nil && p.regionFields == nil {
			if parent := p.master.Find(catalog.LevelRegion, p.zoneNode.RegionID); parent != nil {
				replace(catalog.RegionKeys, p.master.RegionFields(parent))
			}
		}
	}
	if p.node != nil {
		topology.Put(host, p.nodeID)
		catalog.ForgetHostFieldSources(host, []string{"topology_node", "business_group"})
		catalog.RecordHostFieldSources(host, []string{"topology_node"}, catalog.FieldSourceManual, now)
	}
}

// cleared 表示有一处归属被清空，要按区域规则重新归类。
func (b belonging) cleared() bool {
	return slices.ContainsFunc([]*string{b.region, b.zone, b.node}, func(ref *string) bool { return ref != nil && *ref == "" })
}

func (b belonging) empty() bool { return b.region == nil && b.zone == nil && b.node == nil }

func (a API) create(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	in := readEdit(body, true)
	raw, _ := body.Text("lifecycleStatus", "生命周期必须为字符串")
	lifecycle := catalog.NormalizeHostLifecycle(raw)
	if !body.Bad("lifecycleStatus") && (lifecycle == "" || lifecycle == catalog.HostLifecycleRetired) {
		body.Reject("lifecycleStatus", "新建主机的生命周期状态只能为 planned、active 或 maintenance")
	}
	group := readReference(body, "businessGroup", "业务节点名称")
	body.Only("hostName", "address", "lifecycleStatus", "regionId", "securityZoneId", "businessGroup", "description", "labels")
	if !body.OK(w) {
		return
	}
	var host catalog.Doc
	if change(w, r, scope, func(tx *sql.Tx) error {
		at, err := loadPlaces(r.Context(), tx, scope)
		if err != nil {
			return err
		}
		text := ""
		if group != nil {
			// 旧调用传的是节点名称。对得上唯一节点就挂上去，对不上按文字留着。
			if node, ok := at.topology.Find(*group); ok {
				in.to.node = &node.ID
			} else {
				text = *group
			}
		}
		if at.rules, err = region.Rules(r.Context(), tx, scope.Env, true); err != nil {
			return err
		}
		if host, err = in.newHost(scope, at, lifecycle, text); err != nil {
			return err
		}
		other, err := otherHost(r.Context(), tx, scope.App, *in.name, *in.address, "")
		if err != nil {
			return err
		}
		if other != nil {
			return catalog.NewRejected(http.StatusConflict, hostTaken)
		}
		return insertHost(r.Context(), tx, scope, host)
	}) {
		respond(w, r, scope, http.StatusCreated, host)
	}
}

// edit 是对一台主机的改动，nil 的不动。
type edit struct {
	name, address, description *string
	labels                     *map[string]string
	to                         belonging
}

// readEdit 读出改动。create 为真时主机名和地址必填。
func readEdit(body *httpx.JSONObject, create bool) edit {
	return edit{
		name: readHostName(body, create), address: readAddress(body, create), description: readDescription(body),
		labels: readLabels(body), to: readBelonging(body),
	}
}

// newHost 组装一台新主机。group 是对应不到节点的业务分组文字，没有时为空。
func (e edit) newHost(scope catalog.Scope, at places, lifecycle, group string) (catalog.Doc, error) {
	place, err := e.to.resolve(at)
	if err != nil {
		return nil, err
	}
	host := catalog.Doc{"host_name": *e.name, "host_innerip": *e.address, "lifecycle_status": lifecycle}
	setText(host, "description", e.description)
	setLabels(host, e.labels)
	if group != "" {
		setText(host, "business_group", &group)
	}
	now := time.Now().UTC()
	place.put(host, now)
	finishHost(scope, at, host, now)
	return host, nil
}

func insertHost(ctx context.Context, tx *sql.Tx, scope catalog.Scope, host catalog.Doc) error {
	if err := catalog.Persist(ctx, tx, catalog.HostKind, host, true); err != nil {
		return err
	}
	return scope.Audit(ctx, tx, "cmdb.host.create", host.Str("id"), map[string]any{"name": host.Str("host_name"), "address": host.Str("host_innerip")})
}

// apply 改一台已经锁住的主机并保存。
func (e edit) apply(ctx context.Context, tx *sql.Tx, scope catalog.Scope, at places, host catalog.Doc) error {
	if catalog.IsHostDocRetired(host) {
		return httpx.ReleaseConflict("已退役主机不能修改，请先恢复")
	}
	place, err := e.to.resolve(at)
	if err != nil {
		return err
	}
	before := maps.Clone(host)
	renamed, err := rename(ctx, tx, scope, host, e.name, e.address)
	if err != nil {
		return err
	}
	setText(host, "description", e.description)
	setLabels(host, e.labels)
	place.put(host, time.Now().UTC())
	if e.to.cleared() || renamed || e.labels != nil {
		if at.rules == nil {
			if at.rules, err = region.Rules(ctx, tx, scope.Env, true); err != nil {
				return err
			}
		}
		at.classify(host, time.Now().UTC())
	}
	if e.to.node != nil {
		if err = topology.Detach(ctx, tx, scope.Env, scope.App, []string{host.Str("id")}); err != nil {
			return err
		}
	}
	if err = saveHost(ctx, tx, scope.Actor.ID, host); err != nil {
		return err
	}
	return scope.Audit(ctx, tx, "cmdb.host.update", host.Str("id"), map[string]any{"name": host.Str("host_name"), "changes": differences(before, host)})
}

func setText(host catalog.Doc, key string, text *string) {
	if text == nil {
		return
	}
	if *text == "" {
		delete(host, key)
	} else {
		host[key] = *text
	}
	catalog.RecordHostFieldSources(host, []string{key}, catalog.FieldSourceManual, time.Now().UTC())
}

func setLabels(host catalog.Doc, labels *map[string]string) {
	if labels == nil {
		return
	}
	stored := map[string]any{}
	for key, value := range *labels {
		stored[key] = value
	}
	if len(stored) == 0 {
		delete(host, "labels")
	} else {
		host["labels"] = stored
	}
	catalog.RecordHostFieldSources(host, []string{"labels"}, catalog.FieldSourceManual, time.Now().UTC())
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	revision, in := readRevision(body, true), readEdit(body, false)
	body.Only("revision", "hostName", "address", "regionId", "securityZoneId", "topologyNodeId", "description", "labels")
	if !body.OK(w) {
		return
	}
	var host catalog.Doc
	if change(w, r, scope, func(tx *sql.Tx) error {
		hosts, err := lockHosts(r.Context(), tx, scope.App, []string{r.PathValue("hostId")})
		if err != nil {
			return err
		}
		host = hosts[0]
		if err = checkRevision(host, revision); err != nil {
			return err
		}
		at, err := loadPlaces(r.Context(), tx, scope)
		if err != nil {
			return err
		}
		return in.apply(r.Context(), tx, scope, at, host)
	}) {
		respond(w, r, scope, http.StatusOK, host)
	}
}

// shown 是审计里会写明前后变化的字段。
var shown = map[string]string{
	"host_name": "主机名", "host_innerip": "IP 地址", "region_name": "区域", "region_code": "区域编码", "group_name": "安全域",
	"topology_node": "业务节点", "description": "说明",
}

func differences(before, after catalog.Doc) map[string]any {
	out := map[string]any{}
	for key, label := range shown {
		if from, to := before.Str(key), after.Str(key); from != to {
			out[label] = map[string]string{"from": from, "to": to}
		}
	}
	return out
}

// rename 改主机名和 IP。已经接入 hiops-agent 的主机不能改：节点靠名称和地址认主机，改了就对不上。
// 写进部署规划的主机不能改名，规划里记的是主机名。
func rename(ctx context.Context, tx *sql.Tx, scope catalog.Scope, host catalog.Doc, name, address *string) (bool, error) {
	newName, newAddress := host.Str("host_name"), host.Str("host_innerip")
	if name != nil {
		newName = *name
	}
	if address != nil {
		newAddress = *address
	}
	nameChanged, addressChanged := newName != host.Str("host_name"), newAddress != host.Str("host_innerip")
	if !nameChanged && !addressChanged {
		return false, nil
	}
	var fields httpx.FieldErrors
	reject := func(message string) (bool, error) {
		if nameChanged {
			fields.Add("hostName", message)
		}
		if addressChanged {
			fields.Add("address", message)
		}
		return false, &fields
	}
	nodes, err := hostNodes(ctx, tx, scope.Env, host)
	if err != nil {
		return false, err
	}
	if len(nodes) > 0 || catalog.ComputeHostChannelType(host) != catalog.HostChannelNone {
		return reject("主机已接入 hiops-agent，名称和 IP 不能改")
	}
	if nameChanged {
		var planned bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_site_service_bindings WHERE env_id=$1 AND hosts ?| $2)`,
			scope.Env, pq.Array([]string{host.Str("host_name")})).Scan(&planned); err != nil {
			return false, err
		}
		if planned {
			fields.Add("hostName", "主机写在部署规划里，请先在规划里换掉再改名")
			return false, &fields
		}
	}
	other, err := otherHost(ctx, tx, scope.App, newName, newAddress, host.Str("id"))
	if err != nil {
		return false, err
	}
	if other != nil {
		return reject(hostTaken)
	}
	host["host_name"], host["host_innerip"] = newName, newAddress
	return true, nil
}

func (a API) batchAssign(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	ids, to := readIDs(body, "调整"), readBelonging(body)
	body.Only("ids", "regionId", "securityZoneId", "topologyNodeId")
	if to.empty() && !body.Errors.Any() {
		body.Reject("body", "请至少选择一项要调整的归属")
	}
	if !body.OK(w) {
		return
	}
	result := HostBatchResult{IDs: ids}
	if change(w, r, scope, func(tx *sql.Tx) error {
		ctx := r.Context()
		hosts, err := lockHosts(ctx, tx, scope.App, ids)
		if err != nil {
			return err
		}
		at, err := loadPlaces(ctx, tx, scope)
		if err != nil {
			return err
		}
		place, err := to.resolve(at)
		if err != nil {
			return err
		}
		if to.node != nil {
			if err = topology.Detach(ctx, tx, scope.Env, scope.App, ids); err != nil {
				return err
			}
		}
		if to.cleared() {
			if at.rules, err = region.Rules(ctx, tx, scope.Env, true); err != nil {
				return err
			}
		}
		return eachHost(hosts, "都没有调整", func(host catalog.Doc) error {
			if catalog.IsHostDocRetired(host) {
				return httpx.ReleaseConflict("已退役，请先恢复")
			}
			before := maps.Clone(host)
			place.put(host, time.Now().UTC())
			if to.cleared() {
				at.classify(host, time.Now().UTC())
			}
			changes := differences(before, host)
			if len(changes) == 0 {
				return nil
			}
			result.Changed++
			if err := saveHost(ctx, tx, scope.Actor.ID, host); err != nil {
				return err
			}
			return scope.Audit(ctx, tx, "cmdb.host.assign", host.Str("id"), map[string]any{"name": host.Str("host_name"), "changes": changes})
		})
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}
