package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	groupBuiltins       = []string{"t_host", "t_biz", "t_org", "t_net", "t_mid", "t_default"}
	modelBuiltins       = []string{"m_module", "m_set", "m_biz", "m_process", "m_tenant", "m_region", "m_security_area", "m_host"}
	associationBuiltins = []string{"belong", "group", "bk_mainline", "run", "connect", "default"}
	columnID            = regexp.MustCompile("^[0-9a-z_]*$")
	associationID       = regexp.MustCompile("^[a-z_]*$")
)

func (s service) list(kind string, d doc, r *http.Request) (result, error) {
	p := Where(kind)
	sort := "seq"
	limit, offset := 9999, 0
	var page *pageInfo
	if HasText(d.Str("id")) {
		p.Add("id=?", d.Str("id"))
	}
	switch kind {
	case groups:
		p.Optional("uniqueId", d.Str("uniqueId"))
		// The original group controller maps groupName to the model_name index field.
		if HasText(d.Str("groupName")) {
			p.Match("modelName", d.Str("groupName"))
		}
		if app := d.Str("appid"); HasText(app) {
			p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
		}
	case models:
		p.Optional("uniqueId", d.Str("uniqueId"))
		p.Optional("modelName", d.Str("modelName"))
		p.Add("(payload->>'appid' IN ('cmdb_system',?) OR payload->>'scope'='0')", d.Str("appid"))
	case columns:
		for _, key := range []string{"uniqueId", "propertyId", "propertyName"} {
			p.Optional(key, d.Str(key))
		}
		if source := d.Str("source"); HasText(source) {
			p.Add("payload->>'source' LIKE ? ESCAPE '\\'", Wildcard(source))
		}
		sort = "COALESCE((payload->>'order')::integer,0), seq"
	case types:
		p.Optional("asstName", d.Str("asstName"))
		if app := d.Str("appId"); HasText(app) {
			p.Add("payload->>'appId' IN ('cmdb_system',?)", app)
		}
		page = &pageInfo{PageSize: 10, PageNumber: 1}
		for key, target := range map[string]*int{"pageSize": &page.PageSize, "pageNumber": &page.PageNumber} {
			if value := r.URL.Query().Get(key); value != "" {
				n, err := strconv.ParseInt(value, 10, 32)
				if err != nil {
					return result{}, rejected{201, err.Error()}
				}
				if n > 0 {
					*target = int(n)
				}
			}
		}
		page.Start = int(int32(page.PageNumber-1) * int32(page.PageSize))
		limit, offset = page.PageSize, (page.PageNumber-1)*page.PageSize
	case associations:
		app := d.Str("appId")
		if !HasText(app) {
			return result{}, invalid("check id/appid error")
		}
		if caller := RequestApp(r); !HasText(caller) || caller != app {
			return result{}, invalid("check appid error")
		}
		if src := d.Str("srcModel"); HasText(src) {
			p.Add("(payload->>'srcModel'=? OR payload->>'destModel'=?)", src)
		}
		p.Match("appId", app)
	}
	ctx := r.Context()
	q := reader(s.DB)
	if page != nil {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return result{}, err
		}
		defer tx.Rollback()
		q = tx
		page.TotalSize, err = Count(ctx, tx, p)
		if err != nil {
			return result{}, err
		}
	}
	rows, err := Many(ctx, q, p, sort, limit, offset)
	if err != nil {
		return result{}, err
	}
	if kind == associations && len(rows) == 0 {
		p.Args[len(p.Args)-1] = systemApp
		rows, err = Many(ctx, q, p, sort, limit, offset)
		if err != nil {
			return result{}, err
		}
	}
	for i, row := range rows {
		rows[i] = wire(kind, row)
	}
	out := Success(rows)
	out.PageInfo = page
	return out, nil
}

func Wildcard(input string) string {
	var out strings.Builder
	out.WriteByte('%')
	for _, c := range input {
		switch c {
		case '*':
			out.WriteByte('%')
		case '?':
			out.WriteByte('_')
		case '%', '_', '\\':
			out.WriteByte('\\')
			out.WriteRune(c)
		default:
			out.WriteRune(c)
		}
	}
	out.WriteByte('%')
	return out.String()
}

func (s service) write(kind string, d doc, r *http.Request) (result, error) {
	ctx := r.Context()
	actor := r.Header.Get("userid")
	app := RequestApp(r)
	if r.Method == http.MethodPost && kind == columns && d["fieldType"] == nil {
		return result{}, rejected{201, "fieldType不能为空"}
	}
	tx, err := s.BeginMutation(ctx)
	if err != nil {
		return result{}, err
	}
	defer tx.Rollback()
	out := Success(nil)
	switch r.Method {
	case http.MethodPost:
		err = CreateModel(ctx, tx, kind, d, app, actor)
		if err == nil {
			out = Success(wire(kind, d))
		}
	case http.MethodPut:
		err = update(ctx, tx, kind, d, app, actor)
		if err == nil {
			out = Success(wire(kind, d))
		}
	case http.MethodDelete:
		err = erase(ctx, tx, kind, d.Str("id"), app)
	}
	if err != nil {
		return result{}, err
	}
	if err = tx.Commit(); err != nil {
		return result{}, err
	}
	return out, nil
}

// The legacy checks include predicates over multiple document families. Mutations
// are short and take one transaction lock so two creates cannot both pass a check.
func (s service) BeginMutation(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", mutationLock); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func setHeader(d doc, key, value string) {
	if value == "" {
		d[key] = nil
	} else {
		d[key] = value
	}
}

func CreateModel(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	setHeader(d, "createdBy", actor)
	setHeader(d, "lastUpdatedBy", actor)
	p := Where(kind)
	unique := d.Str("uniqueId")
	var duplicate string
	switch kind {
	case groups, models:
		if !HasText(unique) {
			return rejected{400, "required params uniqunId is blank."}
		}
		if !HasText(d.Str("appid")) {
			return rejected{400, "required param appid is blank."}
		}
		builtins, name := groupBuiltins, "groupName"
		if kind == models {
			builtins, name = modelBuiltins, "modelName"
		}
		duplicate = fmt.Sprintf("model is exists.key:%s,value:%s", unique, d.Shown(name))
		if slices.Contains(builtins, unique) {
			return rejected{400, duplicate}
		}
		p.Match("appid", d.Str("appid"))
		if kind == groups {
			if d["groupName"] == nil {
				return invalid("value cannot be null")
			}
			p.Args = append(p.Args, unique, d.Str("groupName"))
			p.Conditions = append(p.Conditions, fmt.Sprintf("(payload->>'uniqueId'=$%d OR payload->>'groupName'=$%d)", len(p.Args)-1, len(p.Args)))
		} else {
			p.Match("uniqueId", unique)
		}
	case columns:
		setHeader(d, "appid", app)
		if err := checkColumn(d, 400); err != nil {
			return err
		}
		if !HasText(app) {
			return rejected{400, "required param appid is blank."}
		}
		if strings.Contains(d.Str("source"), "2") && !HasText(d.Str("script")) {
			return rejected{400, "choose scan, required param script is not blank!"}
		}
		parent := Where(models)
		parent.Match("uniqueId", unique)
		row, err := First(ctx, tx, parent)
		if err != nil {
			return err
		}
		if row == nil && !slices.Contains(modelBuiltins, unique) {
			return rejected{400, "invalid params, uniqueId is not exists."}
		}
		p.Match("propertyId", d.Str("propertyId"))
		p.Match("appid", app)
		p.Match("uniqueId", unique)
		duplicate = fmt.Sprintf("ModelColumns is exists.key:%s,value:%s", d.Str("propertyId"), d.Shown("propertyName"))
		d["order"] = 999
	case types:
		setHeader(d, "appId", app)
		if !HasText(app) {
			return rejected{400, "required params appId is blank."}
		}
		if !HasText(d.Str("direction")) {
			return rejected{400, "required params direction is blank."}
		}
		if err := checkAssociationType(d, 400); err != nil {
			return err
		}
		if slices.Contains(associationBuiltins, d.Str("asstId")) {
			return rejected{400, "AssociationType is exists.system.key:" + d.Str("asstId")}
		}
		p.Match("appId", app)
		p.Match("asstId", d.Str("asstId"))
		duplicate = fmt.Sprintf("AssociationType is exists.key:%s,value:%s", d.Str("asstId"), app)
	case associations:
		setHeader(d, "appId", app)
		d["uniqueId"] = d.Shown("srcModel") + "_" + d.Shown("asstType") + "_" + d.Shown("destModel")
		if d.Str("asstType") == "bk_mainline" {
			return invalid("bk_mainline this association cannot be added.")
		}
		if err := checkAssociation(ctx, tx, d, 400); err != nil {
			return err
		}
		if !slices.Contains([]string{"1:1", "1:N", "N:N"}, d.Str("mapping")) {
			return rejected{400, "Mapping is not exists.value:" + d.Shown("mapping")}
		}
		p.Match("appId", app)
		p.Match("uniqueId", d.Str("uniqueId"))
		duplicate = fmt.Sprintf("ModelAssociation is exists.key:%s,value:%s", d.Str("uniqueId"), app)
	}
	prior, err := First(ctx, tx, p)
	if err != nil {
		return err
	}
	if prior != nil {
		return rejected{400, duplicate}
	}
	if kind != columns || !HasText(d.Str("id")) {
		d["id"] = NewID(kind == types)
	}
	now := Stamp()
	d["createdDate"], d["lastUpdatedDate"] = now, now
	if err = Persist(ctx, tx, kind, d, true); err != nil {
		return err
	}
	if kind == associations {
		for _, key := range []string{"srcModel", "destModel"} {
			if err = AddCoordinates(ctx, tx, app, d.Str(key)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkColumn(d doc, status int) error {
	switch {
	case !HasText(d.Str("uniqueId")) || JavaLength(d.Str("uniqueId")) > 32:
		return rejected{status, "required params uniqunId is blank or longer than 32."}
	case JavaLength(d.Str("propertyName")) > 15 && HasText(d.Str("propertyName")):
		return rejected{status, "propertyName is blank or longer than 15."}
	case JavaLength(d.Str("propertyId")) > 20 && HasText(d.Str("propertyId")):
		return rejected{status, "propertyId is blank or longer than 20."}
	case d["propertyId"] == nil:
		return invalid("")
	case !columnID.MatchString(d.Str("propertyId")):
		return rejected{status, "propertyId is not valid. propertyId only can contains Lowercase letters, number or _"}
	}
	choices := []string{"0", "04"}
	if d.Str("uniqueId") == "m_host" {
		choices = []string{"0", "01", "02", "03"}
	}
	if !slices.Contains(choices, d.Str("source")) {
		return rejected{status, "source is not valid."}
	}
	return nil
}

func checkAssociationType(d doc, status int) error {
	for _, entry := range []struct{ key, message string }{
		{"asstName", "required params asstName is blank or longer than 32."},
		{"asstId", "required params asstId is blank or longer than 32."},
		{"srcDes", "required params srcDes is longer than 32."},
		{"destDes", "required params destDes is longer than 32."},
	} {
		value := d.Str(entry.key)
		if !HasText(value) || JavaLength(value) > 32 {
			return rejected{status, entry.message}
		}
		if entry.key == "asstId" && !associationID.MatchString(value) {
			return rejected{status, "required params asstId params can contain only lowercase letters and _ "}
		}
	}
	if !slices.Contains([]string{"none", "src_to_dest", "bidirectional"}, d.Str("direction")) {
		return rejected{status, "Direction is not exists.value:" + d.Shown("direction")}
	}
	return nil
}

func checkAssociation(ctx context.Context, tx *sql.Tx, d doc, status int) error {
	for _, key := range []string{"appId", "srcModel", "destModel", "asstType", "mapping"} {
		if !HasText(d.Str(key)) {
			return rejected{status, "required params " + key + " is blank."}
		}
	}
	if JavaLength(d.Str("modelAssociationDesc")) > 32 && HasText(d.Str("modelAssociationDesc")) {
		return rejected{status, "params modelAssociationDesc is longer than 32."}
	}
	p := Where(types)
	p.Add("payload->>'appId' IN ('cmdb_system',?)", d.Str("appId"))
	p.Match("asstId", d.Str("asstType"))
	prior, err := First(ctx, tx, p)
	if err != nil {
		return err
	}
	if prior == nil && !slices.Contains(associationBuiltins, d.Str("asstType")) {
		return rejected{status, "required asstType is not valid."}
	}
	return nil
}

func update(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	id := d.Str("id")
	unique := d.Str("uniqueId")
	missing := "invalid params, model is not exists."
	immutable := "bad request params, uniqueId can't update."
	identity := "uniqueId"
	switch kind {
	case groups:
		if !HasText(unique) {
			return invalid("required params uniqunId is blank.")
		}
	case models:
		setHeader(d, "lastUpdatedBy", actor)
		if !HasText(unique) || JavaLength(unique) > 32 {
			return invalid("required params uniqunId is blank or longer than 32")
		}
		if HasText(d.Str("modelName")) && JavaLength(d.Str("modelName")) > 32 {
			return invalid("params modelName is blank or longer than 32")
		}
	case columns:
		setHeader(d, "lastUpdatedBy", actor)
		if err := checkColumn(d, -1); err != nil {
			return err
		}
		missing = "invalid params, property is not exists."
	case types:
		setHeader(d, "lastUpdatedBy", actor)
		if !HasText(id) {
			return invalid("required params id is blank.")
		}
		missing = "invalid params, AssociationType is not exists."
		identity, immutable = "asstId", "bad request params, asstId can't update."
	case associations:
		setHeader(d, "lastUpdatedBy", actor)
		setHeader(d, "appId", app)
		missing = "check appid error/ModelAssociation is not exist"
		immutable = "bad request params, asstId can't update."
	}
	prior, err := ByID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if prior == nil || (kind == associations && prior.Str("appId") != app) {
		return invalid(missing)
	}
	if kind == columns && HasText(d.Str("appid")) && d.Str("appid") != prior.Str("appid") {
		return invalid("bad request params, appid can't update.")
	}
	if kind == associations {
		if err = checkAssociation(ctx, tx, d, -1); err != nil {
			return err
		}
	}
	if HasText(d.Str(identity)) && d.Str(identity) != prior.Str(identity) {
		return invalid(immutable)
	}
	if kind == types {
		if err = checkAssociationType(d, -1); err != nil {
			return err
		}
	}
	if kind == models || kind == columns {
		d["type"] = prior["type"]
	}
	if kind == models {
		d["appid"] = prior["appid"]
	}
	d["lastUpdatedDate"] = Stamp()
	if err = Persist(ctx, tx, kind, d, kind == types); err != nil {
		return err
	}
	if kind == models {
		p := Where(topology)
		p.Match("appId", app)
		p.Match("objId", unique)
		node, err := First(ctx, tx, p)
		if err != nil {
			return err
		}
		if node != nil {
			return Persist(ctx, tx, topology, doc{"id": node["id"], "icon": d["icon"], "type": d["type"]}, false)
		}
	}
	return nil
}

func erase(ctx context.Context, tx *sql.Tx, kind, id, app string) error {
	if !HasText(id) {
		switch kind {
		case groups:
			return invalid("required params uniqunId is blank")
		case models, columns:
			return invalid("required params uniqunId is blank.")
		case types:
			return invalid("required params id is blank.")
		default:
			return invalid("required params id is blank")
		}
	}
	row, err := ByID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if kind == associations && (row == nil || row.Str("appId") != app) {
		return invalid("check appid error/ModelAssociation is not exist")
	}
	if row == nil {
		if kind == types {
			return invalid("invalid params, AssociationType is not exists.")
		}
		return invalid("invalid params, model is not exists.")
	}
	if (kind == groups && slices.Contains(groupBuiltins, row.Str("uniqueId"))) ||
		(kind == models && slices.Contains(modelBuiltins, row.Str("uniqueId"))) {
		return invalid("invalid params, can not to delete system model.")
	}
	if kind == models {
		if err = DeleteTopologyNode(ctx, tx, row); err != nil {
			return err
		}
	}
	return Remove(ctx, tx, kind, id)
}

func AddCoordinates(ctx context.Context, tx *sql.Tx, app, model string) error {
	p := Where(models)
	p.Match("appid", app)
	p.Match("uniqueId", model)
	row, err := First(ctx, tx, p)
	if err != nil || row == nil {
		return err
	}
	if row.Str("positionX") != "" && row.Str("positionY") != "" {
		return nil
	}
	return Persist(ctx, tx, models, doc{"id": row["id"], "positionX": randomCoordinate(), "positionY": randomCoordinate()}, false)
}

func randomCoordinate() string {
	var bytes [4]byte
	rand.Read(bytes[:])
	return strconv.FormatInt(int64(int32(binary.BigEndian.Uint32(bytes[:]))), 10)
}

func (s service) Reorder(w http.ResponseWriter, r *http.Request) {
	var items []doc
	if err := DecodeJSON(w, r, &items); err != nil || items == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	normalized := make([]doc, 0, len(items))
	for _, item := range items {
		if item == nil {
			WriteJSON(w, r, Failure(invalid("")))
			return
		}
		row, err := Bind(columns, item)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if row["id"] != nil {
			normalized = append(normalized, row)
		}
	}
	ctx := r.Context()
	tx, err := s.BeginMutation(ctx)
	if err == nil {
		defer tx.Rollback()
		for _, row := range normalized {
			old, lookup := ByID(ctx, tx, columns, row.Str("id"))
			err = lookup
			if err == nil && old != nil {
				err = Persist(ctx, tx, columns, row, false)
			}
			if err != nil {
				break
			}
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		WriteJSON(w, r, Failure(err))
		return
	}
	WriteJSON(w, r, Success(nil))
}
