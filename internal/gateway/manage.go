package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
)

const RouterPrefix = httpx.LegacyPrefix + "/runtime/routerManage"

const ManageSchema = `
ALTER TABLE legacy_runtime_router ADD COLUMN name text;
CREATE INDEX legacy_runtime_router_name ON legacy_runtime_router(name);
CREATE INDEX legacy_limit_config_appkey ON legacy_limit_config((payload->>'appKey'));
CREATE INDEX legacy_limit_config_router ON legacy_limit_config((payload->>'routerId'));
`

type manager struct {
	handlers
	db *sql.DB
}

func (s handlers) registerManage(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler) {
	m := manager{s, db}
	routes := []struct {
		path    string
		methods map[string]http.HandlerFunc
		allow   string
	}{
		{Prefix, map[string]http.HandlerFunc{"POST": m.saveRule, "PUT": m.updateRule, "DELETE": m.deleteRule}, "POST,PUT,DELETE,OPTIONS"},
		{Prefix + "/upload", map[string]http.HandlerFunc{"POST": m.uploadRules}, "POST,OPTIONS"},
		{Prefix + "/batchauth", map[string]http.HandlerFunc{"PUT": m.batchAuth}, "PUT,OPTIONS"},
		{RouterPrefix + "/save", map[string]http.HandlerFunc{"POST": m.saveRouter}, "POST,OPTIONS"},
		{RouterPrefix + "/list", map[string]http.HandlerFunc{"POST": m.listRouter}, "POST,OPTIONS"},
		{RouterPrefix + "/delData", map[string]http.HandlerFunc{"POST": m.deleteRouter}, "POST,OPTIONS"},
		{RouterPrefix + "/update", map[string]http.HandlerFunc{"POST": m.updateRouter}, "POST,OPTIONS"},
	}
	for _, route := range routes {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				w.Header().Set("Allow", route.allow)
				return
			}
			if handle := route.methods[r.Method]; handle != nil {
				handle(w, r)
				return
			}
			auxiliaryError(w, "系统错误！")
		})
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(route.path, h)
		mux.Handle(route.path+"/{$}", h)
	}
}

func (m manager) transact(ctx context.Context, onError string, operation func(*Store) result) result {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return failed(-1, onError)
	}
	defer tx.Rollback()
	// Share the old global key before either local lock. Rule and router
	// mutations both take the physical table keys in the same order, since
	// deleting a router also inspects its limit rules.
	const writeLock = `WITH compatibility AS MATERIALIZED (SELECT pg_advisory_xact_lock_shared(785821901662)),
 rules AS MATERIALIZED (
  SELECT pg_advisory_xact_lock(662,('legacy_limit_config'::regclass::oid::bigint-2147483648)::integer)
  FROM compatibility)
 SELECT pg_advisory_xact_lock(662,('legacy_runtime_router'::regclass::oid::bigint-2147483648)::integer) FROM rules`
	if _, err := tx.ExecContext(ctx, writeLock); err != nil {
		return failed(-1, onError)
	}
	outcome := operation(WithTx(tx))
	if outcome.Status != 200 {
		return outcome
	}
	if err := tx.Commit(); err != nil {
		return failed(-1, onError)
	}
	return outcome
}

func (m manager) audit(w http.ResponseWriter, r *http.Request, operation string, outcome result) {
	if m.AuditManage != nil {
		m.AuditManage(r, operation, outcome.Status)
	}
	write(w, outcome)
}

type rawObject map[string]json.RawMessage

func readManageObject(w http.ResponseWriter, r *http.Request) (rawObject, bool) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" && !(strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")) {
		auxiliaryError(w, "系统错误！")
		return nil, false
	}
	var raw rawObject
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil || raw == nil {
		auxiliaryError(w, "api请求数据解析失败")
		return nil, false
	}
	return raw, true
}

func coerceText(v json.RawMessage) (*string, bool) {
	if len(v) == 0 || string(v) == "null" {
		return nil, true
	}
	var text string
	if json.Unmarshal(v, &text) == nil {
		return &text, true
	}
	if len(v) > 0 && (v[0] == '{' || v[0] == '[') {
		return nil, false
	}
	return new(string(v)), true
}

func coerceBoolean(v json.RawMessage) (*bool, bool) {
	if len(v) == 0 || string(v) == "null" {
		return nil, true
	}
	var b bool
	if json.Unmarshal(v, &b) == nil {
		return &b, true
	}
	var number int64
	if json.Unmarshal(v, &number) == nil {
		return new(number != 0), true
	}
	var text string
	if json.Unmarshal(v, &text) != nil {
		return nil, false
	}
	switch strings.TrimSpace(text) {
	case "true", "True", "TRUE":
		return new(true), true
	case "false", "False", "FALSE":
		return new(false), true
	case "", "null":
		return nil, true
	}
	return nil, false
}

func decodeLimit(raw rawObject) (LimitConfig, *string, error) {
	var row LimitConfig
	known := make(rawObject, len(raw))
	for _, prop := range configStrings {
		value, valid := coerceText(raw[prop])
		if !valid {
			return row, nil, fmt.Errorf("invalid %s", prop)
		}
		if value != nil {
			known[prop], _ = json.Marshal(*value)
		}
	}
	for _, prop := range []string{"isLimit", "needAuthorize"} {
		value, valid := coerceBoolean(raw[prop])
		if !valid {
			return row, nil, fmt.Errorf("invalid %s", prop)
		}
		if value != nil {
			known[prop], _ = json.Marshal(*value)
		}
	}
	for _, prop := range []string{"authAppids", "uriVariables", "parameters"} {
		if value, present := raw[prop]; present {
			known[prop] = value
		}
	}
	// Jackson accepts decimal strings and integer-compatible numeric tokens
	// for the explicitly Integer-typed buckets.
	if limit := raw["limit"]; len(limit) > 0 && string(limit) != "null" {
		var levels map[string]json.RawMessage
		if err := json.Unmarshal(limit, &levels); err != nil {
			return row, nil, err
		}
		ints := make(map[string]*int32, len(levels))
		for key, value := range levels {
			n, valid := coerceBucket(value)
			if !valid {
				return row, nil, fmt.Errorf("invalid limit bucket")
			}
			ints[key] = n
		}
		known["limit"], _ = json.Marshal(ints)
	}
	id, _ := coerceText(known["id"])
	data, err := json.Marshal(known)
	if err != nil {
		return row, nil, err
	}
	err = json.Unmarshal(data, &row)
	return row, id, err
}

func coerceBucket(value json.RawMessage) (*int32, bool) {
	if string(value) == "null" {
		return nil, true
	}
	var str string
	if json.Unmarshal(value, &str) == nil {
		str = strings.TrimSpace(str)
		if str == "" || str == "null" {
			return nil, true
		}
		num, err := strconv.ParseInt(str, 10, 32)
		if err != nil {
			return nil, false
		}
		return new(int32(num)), true
	}
	if num, err := strconv.ParseFloat(string(value), 64); err == nil && num >= -2147483648 && num <= 2147483647 {
		return new(int32(num)), true
	}
	return nil, false
}

func (m manager) saveRule(w http.ResponseWriter, r *http.Request) {
	raw, ok := readManageObject(w, r)
	if !ok {
		return
	}
	row, _, err := decodeLimit(raw)
	if err != nil {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	var outcome result
	switch {
	case !presentText(row.AppID):
		outcome = failed(400, "required parameter appid is blank.")
	case !presentText(row.URL):
		outcome = failed(400, "required parameter url is blank.")
	default:
		outcome = m.createRule(r.Context(), row, requestActor(r))
	}
	m.audit(w, r, "add runtime api", outcome)
}

func (m manager) createRule(ctx context.Context, row LimitConfig, actor *string) result {
	if row.CreateBy == nil {
		if actor == nil {
			return failed(-1, "userid in headers or createBy in uploadFile is null")
		}
		row.CreateBy = actor
	}
	if actor != nil {
		row.LastUpdateBy = actor
	}
	if !presentText(row.AppKey) {
		row.AppKey = new(uuid())
	}
	if !hasText(row.ID) {
		row.ID = strings.ReplaceAll(uuid(), "-", "")
	}
	if row.LastUpdateBy == nil {
		row.LastUpdateBy = row.CreateBy
	}
	fillRuleLimits(&row)
	now := m.nowString()
	row.CreateDate, row.LastUpdateDate = &now, &now
	return m.transact(ctx, "保存失败", func(s *Store) result {
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy_limit_config WHERE payload->>'appKey'=$1)`, *row.AppKey).Scan(&exists); err != nil {
			return failed(-1, "查找失败")
		}
		if exists {
			return failed(-1, fmt.Sprintf("appKey:%s is exists.", *row.AppKey))
		}
		if err := s.SaveLimitConfig(ctx, row); err != nil {
			return failed(-1, "保存失败")
		}
		return ok(row, 1, nil)
	})
}

func (m manager) updateRule(w http.ResponseWriter, r *http.Request) {
	raw, valid := readManageObject(w, r)
	if !valid {
		return
	}
	row, id, err := decodeLimit(raw)
	if err != nil {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	outcome := failed(-1, "value cannot be null")
	if id != nil {
		outcome = m.applyRuleUpdate(r.Context(), row, requestActor(r))
	}
	m.audit(w, r, "update runtime api", outcome)
}

func (m manager) applyRuleUpdate(ctx context.Context, row LimitConfig, actor *string) result {
	return m.transact(ctx, "更新失败", func(s *Store) result {
		var original []byte
		err := s.db.QueryRowContext(ctx, `SELECT payload FROM legacy_limit_config WHERE id=$1`, row.ID).Scan(&original)
		if err == sql.ErrNoRows {
			return failed(-1, "invalid params.")
		}
		if err != nil {
			return failed(-1, "查找失败")
		}
		now := m.nowString()
		if row.AuthAppIDs != nil {
			for _, app := range *row.AuthAppIDs {
				if app == nil {
					return failed(-1, "")
				}
				if _, exists := app["createdTime"]; !exists {
					app["createdTime"] = &now
				}
			}
		}
		fillRuleLimits(&row)
		row.LastUpdateDate = &now
		if actor != nil {
			row.LastUpdateBy = actor
		}
		merged, err := mergeRule(original, row)
		if err != nil {
			return failed(-1, "更新失败")
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE legacy_limit_config SET payload=$2::jsonb,
   create_date=$2::jsonb->>'createDate',last_update_date=$2::jsonb->>'lastUpdateDate' WHERE id=$1`, row.ID, merged); err != nil {
			return failed(-1, "更新失败")
		}
		return ok(row, 1, nil)
	})
}

func mergeRule(original []byte, row LimitConfig) ([]byte, error) {
	var prior, patch map[string]any
	decode := func(data []byte, target *map[string]any) error {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		return d.Decode(target)
	}
	if err := decode(original, &prior); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	if err := decode(raw, &patch); err != nil {
		return nil, err
	}
	delete(patch, "id")
	mergeObject(prior, patch)
	return json.Marshal(prior)
}

func mergeObject(prior, patch map[string]any) {
	for key, value := range patch {
		if obj, ok := value.(map[string]any); ok {
			if current, ok := prior[key].(map[string]any); ok {
				mergeObject(current, obj)
				continue
			}
		}
		prior[key] = value
	}
}

func (m manager) deleteRule(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media == "application/x-www-form-urlencoded" {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			auxiliaryError(w, "系统错误！")
			return
		}
		form, err := url.ParseQuery(string(data))
		if err != nil {
			auxiliaryError(w, "系统错误！")
			return
		}
		for name, vals := range form {
			values[name] = append(values[name], vals...)
		}
	}
	app, key := strings.Join(values["appid"], ","), strings.Join(values["appKey"], ",")
	outcome := failed(400, "The appid or appkey cannot be null!")
	if app != "" && key != "" {
		outcome = m.transact(r.Context(), "删除失败", func(s *Store) result {
			_, err := s.db.ExecContext(r.Context(), `DELETE FROM legacy_limit_config WHERE payload->>'appid'=$1 AND payload->>'appKey'=$2`, app, key)
			if err != nil {
				return failed(-1, "删除失败")
			}
			return ok(nil, 0, nil)
		})
	}
	m.audit(w, r, "delete runtime api", outcome)
}

func (m manager) uploadRules(w http.ResponseWriter, r *http.Request) {
	// Match the Spring Boot servlet defaults for multipart file/request size.
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		auxiliaryError(w, "系统错误！")
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, meta, err := r.FormFile("file")
	if err != nil {
		auxiliaryError(w, "系统错误！")
		return
	}
	defer file.Close()
	if meta.Size > 1<<20 {
		auxiliaryError(w, "系统错误！")
		return
	}
	if !strings.HasSuffix(meta.Filename, ".json") {
		m.audit(w, r, "import runtime api", failed(-1, "file type must be json"))
		return
	}
	var raw []rawObject
	d := json.NewDecoder(file)
	if err := d.Decode(&raw); err != nil {
		m.audit(w, r, "import runtime api", failed(-1, "syntax error"))
		return
	}
	if raw == nil {
		m.audit(w, r, "import runtime api", failed(-1, ""))
		return
	}
	rules := make([]*LimitConfig, 0, len(raw))
	for _, item := range raw {
		if item == nil {
			rules = append(rules, nil)
			continue
		}
		row, _, err := decodeLimit(item)
		if err != nil {
			m.audit(w, r, "import runtime api", failed(-1, "syntax error"))
			return
		}
		rules = append(rules, &row)
	}
	outcome := ok(nil, 0, nil)
	for _, row := range rules {
		if row == nil {
			outcome = failed(-1, "")
			break
		}
		missing := ""
		switch {
		case row.AppID == nil:
			missing = "appid"
		case row.Method == nil:
			missing = "method"
		case row.URL == nil:
			missing = "url"
		}
		if missing != "" {
			outcome = failed(400, "required parameter "+missing+" is blank.")
			continue
		}
		if saved := m.createRule(r.Context(), *row, requestActor(r)); saved.Status != 200 {
			outcome = saved
			break
		}
	}
	m.audit(w, r, "import runtime api", outcome)
}

func (m manager) batchAuth(w http.ResponseWriter, r *http.Request) {
	raw, valid := readManageObject(w, r)
	if !valid {
		return
	}
	app, valid := coerceText(raw["appid"])
	if !valid {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	actor, valid := coerceText(raw["userid"])
	if !valid {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	deleteText, valid := coerceText(raw["isDelete"])
	if !valid {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	ids, validIDs := ruleTerms(raw["ids"])
	keys, validKeys := ruleTerms(raw["appKeys"])
	if !validIDs || !validKeys {
		auxiliaryError(w, "api请求数据解析失败")
		return
	}
	targetIDs := nonEmptyTerms(ids)
	targetKeys := nonEmptyTerms(keys)
	var outcome result
	switch {
	case len(ids) == 0 && len(keys) == 0:
		outcome = failed(400, "required parameter appid ids/appkey blank.")
	case !presentText(app):
		outcome = failed(400, "required parameter appid is blank.")
	default:
		remove := deleteText != nil && strings.EqualFold(strings.TrimSpace(*deleteText), "true")
		if !presentText(actor) {
			actor = requestActor(r)
		}
		outcome = m.applyBatchAuth(r.Context(), *app, targetIDs, targetKeys, remove, actor)
	}
	m.audit(w, r, "batchauth runtime api", outcome)
}

func nonEmptyTerms(items []*string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if presentText(item) {
			out = append(out, *item)
		}
	}
	return out
}

func (m manager) applyBatchAuth(ctx context.Context, app string, ids, appKeys []string, remove bool, actor *string) result {
	if len(ids) == 0 && len(appKeys) == 0 {
		return ok(nil, 0, nil)
	}
	return m.transact(ctx, "更新失败", func(s *Store) result {
		var predicates []string
		var args []any
		if len(ids) > 0 {
			args = append(args, pq.Array(ids))
			predicates = append(predicates, fmt.Sprintf("id = ANY($%d)", len(args)))
		}
		if len(appKeys) > 0 {
			args = append(args, pq.Array(appKeys))
			predicates = append(predicates, fmt.Sprintf("(payload->>'appKey') = ANY($%d)", len(args)))
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id, payload FROM legacy_limit_config WHERE `+strings.Join(predicates, " OR ")+` ORDER BY id`, args...)
		if err != nil {
			return failed(-1, "查找失败")
		}
		type matchedRow struct {
			id      string
			payload []byte
		}
		var matched []matchedRow
		for rows.Next() {
			var entry matchedRow
			if err := rows.Scan(&entry.id, &entry.payload); err != nil {
				rows.Close()
				return failed(-1, "查找失败")
			}
			matched = append(matched, entry)
		}
		rows.Close()
		if rows.Err() != nil {
			return failed(-1, "查找失败")
		}
		now := m.nowString()
		updated := 0
		for _, entry := range matched {
			var doc map[string]any
			dec := json.NewDecoder(bytes.NewReader(entry.payload))
			dec.UseNumber()
			if err := dec.Decode(&doc); err != nil {
				return failed(-1, "更新失败")
			}
			auths, changed := updateAuthAppIDs(doc["authAppids"], app, now, remove)
			if !changed {
				continue
			}
			doc["authAppids"] = auths
			doc["lastUpdateDate"] = now
			if actor != nil {
				doc["lastUpdateBy"] = *actor
			}
			encoded, err := json.Marshal(doc)
			if err != nil {
				return failed(-1, "更新失败")
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE legacy_limit_config SET payload=$2::jsonb,
   last_update_date=$2::jsonb->>'lastUpdateDate' WHERE id=$1`, entry.id, encoded); err != nil {
				return failed(-1, "更新失败")
			}
			updated++
		}
		return ok(nil, updated, nil)
	})
}

func updateAuthAppIDs(raw any, app, now string, remove bool) ([]any, bool) {
	existing, _ := raw.([]any)
	if remove {
		kept := make([]any, 0, len(existing))
		changed := false
		for _, item := range existing {
			entry, ok := item.(map[string]any)
			if ok && fmt.Sprint(entry["appid"]) == app {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		return kept, changed
	}
	for _, item := range existing {
		if entry, ok := item.(map[string]any); ok && fmt.Sprint(entry["appid"]) == app {
			return existing, false
		}
	}
	next := append(make([]any, 0, len(existing)+1), existing...)
	next = append(next, map[string]any{"appid": app, "createdTime": now})
	return next, true
}

func ruleTerms(raw json.RawMessage) ([]*string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) != nil {
		return nil, false
	}
	out := make([]*string, 0, len(values))
	for _, value := range values {
		str, valid := coerceText(value)
		if !valid {
			return nil, false
		}
		out = append(out, str)
	}
	return out, true
}

func fillRuleLimits(row *LimitConfig) {
	if row.Limit == nil || len(*row.Limit) == 0 {
		if row.IsLimit != nil && !*row.IsLimit {
			return
		}
		row.Limit = new(map[string]*int32{})
	}
	for _, entry := range []struct {
		name  string
		value int32
	}{
		{"MINUTES", 1000}, {"HOURS", 6000}, {"DAYS", 10000},
	} {
		bound := (*row.Limit)[entry.name]
		if bound == nil || *bound <= 0 {
			(*row.Limit)[entry.name] = new(entry.value)
		}
	}
}

func presentText(value *string) bool { return value != nil && hasText(*value) }
func (m manager) nowString() string  { return m.Now().Format("2006-01-02 15:04:05") }
func requestActor(r *http.Request) *string {
	values := r.Header.Values("userid")
	if len(values) == 0 {
		return nil
	}
	return &values[0]
}
