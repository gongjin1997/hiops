package legacycmdb

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/lib/pq"
)

func sourceScope(kind, app string) predicate {
	p := where(instanceKind(kind))
	p.add("payload->>'appid' IN ('cmdb_system',?)", app)
	return p
}

func (s service) sourceManager(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	defer tx.Rollback()
	tree, err := sourceTree(ctx, tx, requestApp(r))
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	writeJSON(w, r, success(tree))
}

func sourceTree(ctx context.Context, q reader, app string) ([]doc, error) {
	tenants, err := many(ctx, q, sourceScope("m_tenant", app), "seq", searchLimit, 0)
	if err != nil {
		return nil, err
	}
	regions, err := many(ctx, q, sourceScope("m_region", app), "seq", searchLimit, 0)
	if err != nil {
		return nil, err
	}
	areas, err := many(ctx, q, sourceScope("m_security_area", app), "seq", searchLimit, 0)
	if err != nil {
		return nil, err
	}
	attachSourceChildren(regions, areas)
	attachSourceChildren(tenants, regions)
	return tenants, nil
}

func attachSourceChildren(parents, children []doc) {
	grouped := make(map[string][]doc, len(parents))
	for _, child := range children {
		grouped[child.str("belong")] = append(grouped[child.str("belong")], child)
	}
	for _, parent := range parents {
		children := grouped[parent.str("inst_id")]
		if children == nil {
			children = []doc{}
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

func addDynamicHostGroup(ctx context.Context, q reader, p *predicate, app string, input doc) error {
	instID := javaValue(input["instId"])
	if !hasText(instID) {
		return nil
	}
	if input["modelType"] == nil {
		return invalid("")
	}
	group, model := input.str("groupType"), javaValue(input["modelType"])
	switch group {
	case "2":
		// The legacy should-list includes an exists clause, which also
		// covers empty and explicitly matching indexed group identifiers.
		p.conditions = append(p.conditions, nestedHostGroupSQL("group_item->>'group_id' IS NOT NULL"))
	case "3":
		p.conditions = append(p.conditions, "payload->>'group_id' IS NOT NULL")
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
		p.add(query, pq.Array(ids))
	}
	return nil
}

func hostGroupIDs(ctx context.Context, q reader, app, id, model string, service bool) ([]string, error) {
	var levels []string
	switch {
	case !service && model == "m_tenant":
		levels = []string{"m_region", "m_security_area"}
	case service && model == "m_biz":
		levels = []string{"m_set", "m_module"}
	case model == "m_region":
		levels = []string{"m_security_area"}
	}
	ids := []string{id}
	for _, level := range levels {
		p := sourceScope(level, app)
		p.add("payload->>'belong'=ANY(?::text[])", pq.Array(ids))
		descendants, err := many(ctx, q, p, "seq", searchLimit, 0)
		if err != nil {
			return nil, err
		}
		ids = make([]string, 0, len(descendants))
		for _, child := range descendants {
			ids = append(ids, child.str("inst_id"))
		}
	}
	return ids, nil
}

func systemUserHosts(ctx context.Context, q reader, app string, input doc, p predicate, keyword string) ([]doc, error) {
	if input["userName"] == nil {
		return nil, invalid("")
	}
	users := where(systemUser)
	users.match("appid", app)
	users.match("name", javaValue(input["userName"]))
	user, err := first(ctx, q, users)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, invalid("find system user error, user not exist")
	}
	links := where(systemUserHost)
	links.match("appid", app)
	links.match("system_user_oid", user.str("system_user_oid"))
	records, err := many(ctx, q, links, "seq", searchLimit, 0)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, invalid("find system user error")
	}
	names := make(map[string]bool, len(records))
	for _, row := range records {
		names[row.str("host_name")] = true
	}
	addHostKeyword(&p, keyword, false)
	for _, key := range []string{"area", "service"} {
		if val := input[key]; val != nil {
			filter, ok := val.(map[string]any)
			if !ok {
				return nil, invalid(key + " must be an object")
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
	hosts, err := many(ctx, q, p, sort, searchLimit, 0)
	if err != nil {
		return nil, err
	}
	filtered := make([]doc, 0)
	for _, host := range hosts {
		if names[host.str("host_name")] {
			filtered = append(filtered, host)
		}
	}
	return filtered, nil
}

func addOperationHostGroup(ctx context.Context, q reader, p *predicate, app string, filter doc, service bool) error {
	if filter.str("groupType") == "1" {
		condition := "payload->>'group_id' IS NOT NULL"
		if service {
			condition = nestedHostGroupSQL("group_item->>'group_id' IS NOT NULL")
		}
		p.conditions = append(p.conditions, condition)
		return nil
	}
	regions, ok := filter["regions"].([]any)
	if !ok && filter["regions"] != nil {
		return invalid("regions must be an array")
	}
	ids := make([]string, 0)
	if len(regions) == 0 {
		model := "m_tenant"
		if service {
			model = "m_biz"
		}
		var err error
		ids, err = hostGroupIDs(ctx, q, app, filter.str("enterpriseId"), model, service)
		if err != nil {
			return err
		}
	}
	for _, region := range regions {
		row, ok := region.(map[string]any)
		if !ok {
			return invalid("region must be an object")
		}
		if areas, exists := row["securityAreas"]; exists && !service {
			if areas == nil {
				continue
			}
			values, ok := areas.([]any)
			if !ok {
				return invalid("securityAreas must be an array")
			}
			for _, item := range values {
				ids = append(ids, javaValue(item))
			}
			continue
		}
		descendants, err := hostGroupIDs(ctx, q, app, javaValue(row["regionId"]), "m_region", service)
		if err != nil {
			return err
		}
		ids = append(ids, descendants...)
	}
	condition := "payload->>'group_id'=ANY(?::text[])"
	if service {
		condition = nestedHostGroupSQL("group_item->>'group_id'=ANY(?::text[])")
	}
	p.add(condition, pq.Array(ids))
	return nil
}
