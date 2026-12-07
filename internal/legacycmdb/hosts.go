package legacycmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

const (
	HostListPath   = Prefix + "/host/list"
	hostKind       = "cmdb_host_t"
	systemUser     = "cmdb_system_user_t"
	systemUserHost = "cmdb_system_user_host_t"
	searchLimit    = 9999
)

func (s service) hostList(w http.ResponseWriter, r *http.Request) {
	var input doc
	if err := decodeJSON(w, r, &input); err != nil || input == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	page, ok := hostPage(input)
	if !ok {
		// The original controller unboxes both pagination integers before
		// its exception handler for search errors.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 500, "error": "Internal Server Error", "path": r.URL.Path})
		return
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	defer tx.Rollback()
	rows, err := readHosts(ctx, tx, requestApp(r), input, &page)
	if err == nil {
		err = projectObservedHostAgents(ctx, tx, r.PathValue("project"), rows)
	}
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	out := success(rows)
	out.PageInfo = &page
	writeJSON(w, r, out)
}

func hostPage(input doc) (pageInfo, bool) {
	page := pageInfo{PageNumber: 1, PageSize: 10}
	for _, field := range []struct {
		name string
		dst  *int
	}{{"pageNumber", &page.PageNumber}, {"pageSize", &page.PageSize}} {
		raw, ok := input[field.name].(json.Number)
		if !ok {
			return pageInfo{}, false
		}
		value, err := strconv.ParseInt(raw.String(), 10, 32)
		if err != nil {
			return pageInfo{}, false
		}
		if value > 0 {
			*field.dst = int(value)
		}
	}
	page.Start = int(int32(page.PageNumber-1) * int32(page.PageSize))
	return page, true
}

func readHosts(ctx context.Context, q reader, app string, input doc, pg *pageInfo) ([]doc, error) {
	p := where(hostKind)
	p.match("appid", app)
	mode := input.str("type")
	keyword := javaValue(input["keyword"])
	if mode == "1" {
		return systemUserHosts(ctx, q, app, input, p, keyword)
	}
	if mode != "3" {
		if err := addHostConditions(&p, input["conditions"]); err != nil {
			return nil, err
		}
	}
	addHostKeyword(&p, keyword, mode != "2" && mode != "3" && mode != "4")
	switch mode {
	case "2", "4":
		// Mode 4 retains the trusted project binding.
	case "3":
		if hasText(javaValue(input["service_group_id"])) {
			p.add(nestedHostGroupSQL("group_item->>'appid'=?"), app)
		}
	default:
		if err := addDynamicHostGroup(ctx, q, &p, app, input); err != nil {
			return nil, err
		}
	}

	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM legacy_cmdb_documents WHERE "+p.sql(), p.args...).Scan(&pg.TotalSize); err != nil {
		return nil, err
	}
	offset := int64(pg.PageNumber-1) * int64(pg.PageSize)
	if offset+int64(pg.PageSize) > 10000 {
		return nil, invalid("Result window is too large, from + size must be less than or equal to: [10000].")
	}
	sort := "seq"
	if mode != "3" {
		var err error
		sort, err = hostSort(&p, input["sort"])
		if err != nil {
			return nil, err
		}
	}
	rows, err := many(ctx, q, p, sort, pg.PageSize, int(offset))
	if err != nil {
		return nil, err
	}
	if err = mapHostFields(ctx, q, app, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func javaValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func hostFieldExpression(p *predicate, field string) string {
	p.args = append(p.args, pq.Array(strings.Split(field, ".")))
	return fmt.Sprintf("(payload#>>$%d::text[])", len(p.args))
}

func hostSort(p *predicate, raw any) (string, error) {
	if raw == nil {
		return "(payload->>'last_updated_date') COLLATE \"C\" DESC NULLS LAST,seq", nil
	}
	sort, ok := raw.(map[string]any)
	if !ok {
		return "", invalid("sort must be an object")
	}
	field, ok := sort["field"].(string)
	if !ok || field == "" {
		return "", invalid("sort field is required")
	}
	direction := " DESC NULLS LAST,seq"
	if sort["order"] == "ascend" {
		direction = " ASC NULLS LAST,seq"
	}
	return hostFieldExpression(p, field) + " COLLATE \"C\"" + direction, nil
}

func addHostConditions(p *predicate, source any) error {
	if source == nil {
		return nil
	}
	conditions, ok := source.([]any)
	if !ok {
		return invalid("conditions must be an array")
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok {
			return invalid("condition must be an object")
		}
		column, columnOK := condition["column"].(string)
		value, valueOK := condition["value"].(string)
		if !columnOK || !valueOK {
			return invalid("value cannot be null")
		}
		op, _ := condition["operation"].(string)
		field := hostFieldExpression(p, column)
		if column == "status" && value == "false" {
			value = "true"
			if op == "ne" {
				op = "is"
			} else {
				op = "ne"
			}
		}
		switch op {
		case "ne":
			p.add(field+" IS DISTINCT FROM ?", value)
		case "regex":
			p.add(field+" LIKE ? ESCAPE '\\'", dynamicHostPattern(value))
		default:
			p.add(field+"=?", value)
		}
	}
	return nil
}

func dynamicHostPattern(value string) string {
	last := ""
	for _, char := range []string{".", "?", "\"", "@"} {
		if strings.Contains(value, char) {
			last = char
		}
	}
	// DynamicGroupService replaces against the original input each time.
	if last != "" {
		value = strings.ReplaceAll(value, last, "\\"+last)
	}
	var out strings.Builder
	out.WriteByte('%')
	escape := false
	for _, c := range value {
		if !escape && c == '\\' {
			escape = true
			continue
		}
		switch {
		case !escape && c == '*':
			out.WriteByte('%')
		case !escape && c == '?':
			out.WriteByte('_')
		default:
			if c == '%' || c == '_' || c == '\\' {
				out.WriteByte('\\')
			}
			out.WriteRune(c)
		}
		escape = false
	}
	if escape {
		out.WriteString("\\\\")
	}
	out.WriteByte('%')
	return out.String()
}

func addHostKeyword(p *predicate, keyword string, analyzed bool) {
	if !hasText(keyword) {
		return
	}
	parts := strings.Split(keyword, ",")
	if len(parts) > 1 {
		p.add("(payload->>'host_name'=ANY(?::text[]) OR payload->>'host_innerip'=ANY(?::text[]))", pq.Array(parts))
		return
	}
	if analyzed {
		// The default Java branch uses regexp on the analyzed fields rather
		// than a substring match on their .keyword multifields.
		p.args = append(p.args, "[[:alnum:]_]+(?:[.'][[:alnum:]_]+)*")
		p.add(fmt.Sprintf(`EXISTS (SELECT 1 FROM regexp_matches(
			lower(concat_ws(' ',payload->>'host_name',payload->>'host_innerip')),
			$%d,'g') terms(token) WHERE terms.token[1]=?)`, len(p.args)), keyword)
	} else {
		p.add("(strpos(payload->>'host_name',?)>0 OR strpos(payload->>'host_innerip',?)>0)", keyword)
	}
}

func mapHostFields(ctx context.Context, q reader, app string, hosts []doc) error {
	p := where(columns)
	p.match("uniqueId", "m_host")
	p.add("strpos(payload->>'source',?)>0", "01")
	p.add("payload->>'appid' IN ('cmdb_system',?)", app)
	definitions, err := many(ctx, q, p, "CASE WHEN jsonb_typeof(payload->'order')='number' THEN (payload->>'order')::numeric END ASC NULLS LAST,seq", searchLimit, 0)
	if err != nil {
		return err
	}
	for _, definition := range definitions {
		mapping, ok := definition["mappingTable"].(map[string]any)
		if !ok {
			continue
		}
		field := definition.str("propertyId")
		for _, host := range hosts {
			value := javaValue(host[field])
			if mapped, ok := mapping[value]; ok && hasText(value) {
				host[field] = mapped
			}
		}
	}
	return nil
}

// The archived host table reads ap_agent_equipment[0].run_state. Only an
// unambiguous identity with an authenticated Go heartbeat overrides legacy
// observations. Project the current state into the response without editing
// imported equipment records or treating a pending enrollment as installed.
func projectObservedHostAgents(ctx context.Context, q reader, project string, hosts []doc) error {
	if project == "" || len(hosts) == 0 {
		return nil
	}
	names := make([]string, 0, len(hosts))
	addresses := make([]string, 0, len(hosts))
	for _, host := range hosts {
		names = append(names, host.str("host_name"))
		addresses = append(addresses, host.str("host_innerip"))
	}
	rows, err := q.QueryContext(ctx, `SELECT n.name,n.address,
 bool_or(n.disabled_at IS NULL AND n.last_seen >= statement_timestamp()-interval '2 minutes')
 FROM nodes n JOIN (SELECT DISTINCT name,address FROM unnest($2::text[],$3::text[]) AS wanted(name,address)) w
 ON w.name=n.name AND w.address=n.address
 WHERE n.project_id=$1 GROUP BY n.name,n.address
 HAVING count(*)=1 AND bool_or(n.last_seen IS NOT NULL)`, project, pq.Array(names), pq.Array(addresses))
	if err != nil {
		return err
	}
	defer rows.Close()
	observed := make(map[[2]string]bool)
	for rows.Next() {
		var identity [2]string
		var online bool
		if err := rows.Scan(&identity[0], &identity[1], &online); err != nil {
			return err
		}
		observed[identity] = online
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, host := range hosts {
		online, known := observed[[2]string{host.str("host_name"), host.str("host_innerip")}]
		if !known {
			continue
		}
		equipment, _ := host["ap_agent_equipment"].([]any)
		if len(equipment) == 0 {
			equipment = []any{doc{}}
		}
		agent, ok := equipment[0].(map[string]any)
		if !ok {
			agent = doc{}
			equipment[0] = agent
		}
		agent["run_state"] = online
		host["ap_agent_equipment"] = equipment
		host["agent_status"] = strconv.FormatBool(online)
	}
	return nil
}
