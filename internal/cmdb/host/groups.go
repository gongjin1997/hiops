package host

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/lib/pq"
	"hiops/internal/cmdb/catalog"
)

func sourceScope(kind, app string) catalog.Predicate {
	p := catalog.Where(catalog.InstanceKind(kind))
	p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
	return p
}

func (s service) SourceManager(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(err))
		return
	}
	defer tx.Rollback()
	tree, err := sourceTree(ctx, tx, catalog.RequestApp(r))
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(err))
		return
	}
	catalog.WriteJSON(w, r, catalog.Success(tree))
}

func sourceTree(ctx context.Context, q catalog.Reader, app string) ([]catalog.Doc, error) {
	levels, err := catalog.ReadMasterDataLevels(ctx, q, app)
	if err != nil {
		return nil, err
	}
	tenants := levels["m_tenant"]
	regions := levels["m_region"]
	areas := levels["m_security_area"]
	attachSourceChildren(regions, areas)
	attachSourceChildren(tenants, regions)
	return tenants, nil
}

func attachSourceChildren(parents, children []catalog.Doc) {
	grouped := make(map[string][]catalog.Doc, len(parents))
	for _, child := range children {
		grouped[child.Str("belong")] = append(grouped[child.Str("belong")], child)
	}
	for _, parent := range parents {
		children := grouped[parent.Str("inst_id")]
		if children == nil {
			children = []catalog.Doc{}
		}
		parent["child"] = children
	}
}

func nestedHostGroupSQL(condition string) string {
	return `EXISTS (SELECT 1 FROM jsonb_array_elements(
		CASE jsonb_typeof(payload->'service_group')
		WHEN 'array' THEN payload->'service_group'
		WHEN 'object' THEN jsonb_build_array(payload->'service_group')
		ELSE '[]'::jsonb END
	) AS service_groups(group_item) WHERE ` + condition + ")"
}

func addDynamicHostGroup(ctx context.Context, q catalog.Reader, p *catalog.Predicate, app string, input catalog.Doc) error {
	instID := catalog.JavaValue(input["instId"])
	if !catalog.HasText(instID) {
		return nil
	}
	if input["modelType"] == nil {
		return catalog.Invalid("")
	}
	group, model := input.Str("groupType"), catalog.JavaValue(input["modelType"])
	switch group {
	case "2":
		// The legacy should-list includes an exists clause, which also
		// covers empty and explicitly matching indexed group identifiers.
		p.Conditions = append(p.Conditions, nestedHostGroupSQL("group_item->>'group_id' IS NOT NULL"))
	case "3":
		p.Conditions = append(p.Conditions, "payload->>'group_id' IS NOT NULL")
	default:
		service := group == "1"
		ids, err := hostGroupIDs(ctx, q, app, instID, model, service)
		if err != nil {
			return err
		}
		query := "payload->>'group_id'=ANY(?::text[])"
		if service {
			query = nestedHostGroupSQL("group_item->>'group_id'=ANY(?::text[])")
		}
		p.Add(query, pq.Array(ids))
	}
	return nil
}

func hostGroupIDs(ctx context.Context, q catalog.Reader, app, id, model string, service bool) ([]string, error) {
	if !service && catalog.IsMasterDataModel(model) {
		return catalog.MasterDataDescendantIDs(ctx, q, app, id, model)
	}
	var levels []string
	switch {
	case service && model == "m_biz":
		levels = []string{"m_set", "m_module"}
	}
	ids := []string{id}
	for _, level := range levels {
		p := sourceScope(level, app)
		p.Add("payload->>'belong'=ANY(?::text[])", pq.Array(ids))
		descendants, err := catalog.Many(ctx, q, p, "seq", catalog.SearchLimit, 0)
		if err != nil {
			return nil, err
		}
		ids = make([]string, 0, len(descendants))
		for _, child := range descendants {
			ids = append(ids, child.Str("inst_id"))
		}
	}
	return ids, nil
}

func systemUserHosts(ctx context.Context, q catalog.Reader, app string, input catalog.Doc, p catalog.Predicate, keyword string) ([]catalog.Doc, error) {
	if input["userName"] == nil {
		return nil, catalog.Invalid("")
	}
	users := catalog.Where(catalog.SystemUserKind)
	users.Match("appid", app)
	users.Match("name", catalog.JavaValue(input["userName"]))
	user, err := catalog.First(ctx, q, users)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, catalog.Invalid("find system user error, user not exist")
	}
	links := catalog.Where(catalog.SystemUserHost)
	links.Match("appid", app)
	links.Match("system_user_oid", user.Str("system_user_oid"))
	records, err := catalog.Many(ctx, q, links, "seq", catalog.SearchLimit, 0)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, catalog.Invalid("find system user error")
	}
	names := make(map[string]bool, len(records))
	for _, row := range records {
		names[row.Str("host_name")] = true
	}
	addHostKeyword(&p, keyword, false)
	for _, key := range []string{"area", "service"} {
		if val := input[key]; val != nil {
			filter, ok := val.(map[string]any)
			if !ok {
				return nil, catalog.Invalid(key + " must be an object")
			}
			if err := addOperationHostGroup(ctx, q, &p, app, filter, key == "service"); err != nil {
				return nil, err
			}
		}
	}
	sort, err := hostSort(&p, input["sort"])
	if err != nil {
		return nil, err
	}
	hosts, err := catalog.Many(ctx, q, p, sort, catalog.SearchLimit, 0)
	if err != nil {
		return nil, err
	}
	filtered := make([]catalog.Doc, 0)
	for _, host := range hosts {
		if names[host.Str("host_name")] {
			filtered = append(filtered, host)
		}
	}
	return filtered, nil
}

func addOperationHostGroup(ctx context.Context, q catalog.Reader, p *catalog.Predicate, app string, filter catalog.Doc, service bool) error {
	if filter.Str("groupType") == "1" {
		condition := "payload->>'group_id' IS NOT NULL"
		if service {
			condition = nestedHostGroupSQL("group_item->>'group_id' IS NOT NULL")
		}
		p.Conditions = append(p.Conditions, condition)
		return nil
	}
	regions, ok := filter["regions"].([]any)
	if !ok && filter["regions"] != nil {
		return catalog.Invalid("regions must be an array")
	}
	ids := make([]string, 0)
	if len(regions) == 0 {
		model := "m_tenant"
		if service {
			model = "m_biz"
		}
		var err error
		ids, err = hostGroupIDs(ctx, q, app, filter.Str("enterpriseId"), model, service)
		if err != nil {
			return err
		}
	}
	for _, region := range regions {
		row, ok := region.(map[string]any)
		if !ok {
			return catalog.Invalid("region must be an object")
		}
		if areas, exists := row["securityAreas"]; exists && !service {
			if areas == nil {
				continue
			}
			values, ok := areas.([]any)
			if !ok {
				return catalog.Invalid("securityAreas must be an array")
			}
			for _, item := range values {
				ids = append(ids, catalog.JavaValue(item))
			}
			continue
		}
		descendants, err := hostGroupIDs(ctx, q, app, catalog.JavaValue(row["regionId"]), "m_region", service)
		if err != nil {
			return err
		}
		ids = append(ids, descendants...)
	}
	condition := "payload->>'group_id'=ANY(?::text[])"
	if service {
		condition = nestedHostGroupSQL("group_item->>'group_id'=ANY(?::text[])")
	}
	p.Add(condition, pq.Array(ids))
	return nil
}
