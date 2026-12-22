package artifact

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	hiopsstore "hiops/internal/store"
)

//go:embed path_rules_data.sql
var rulesSeed string

var RulesSchema = `CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_ruleset (
 family text NOT NULL, id text NOT NULL, name text NOT NULL, description text, creator text NOT NULL, updater text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(family,id), UNIQUE(family,name)
);
CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_rule (
 family text NOT NULL, id text NOT NULL, ruleset_id text NOT NULL, name text NOT NULL, name_cn text, ` + hiopsstore.BootstrapStoreRule + ` text, ` + hiopsstore.BootstrapRegistryRule + ` text, variables jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(variables)='array'),
 creator text NOT NULL, updater text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(family,id), FOREIGN KEY(family,ruleset_id) REFERENCES ` + hiopsstore.BootstrapTablePrefix + `path_ruleset(family,id) ON DELETE CASCADE,
 UNIQUE(family,ruleset_id,name)
);
CREATE INDEX ` + hiopsstore.BootstrapTablePrefix + `path_rule_time ON ` + hiopsstore.BootstrapTablePrefix + `path_rule(family,ruleset_id,updated_at,id);` + rulesSeed

type service struct {
	wire.Service
}

type artifactRules struct {
	db     *sql.DB
	opts   wire.Options
	family string
	sets   bool
}

func IsRuleQuery(r *http.Request) bool {
	return r.Method == "POST" && (r.URL.Path == wire.RuleFoundationPrefix+"rules/query" || r.URL.Path == wire.RuleFoundationPrefix+"ruleset/query")
}

func RegisterRules(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	for _, prefix := range []string{wire.RuleModelPrefix, wire.RuleFoundationPrefix} {
		family := "model"
		if prefix == wire.RuleFoundationPrefix {
			family = "foundation"
		}
		for _, kind := range []string{"rules", "ruleset"} {
			a := artifactRules{base.DB, opts, family, kind == "ruleset"}
			for _, action := range []string{"query", "save", "update", "delete", "import"} {
				if a.sets && action == "import" {
					continue
				}
				method, path := "POST", prefix+kind+"/"+action
				if prefix == wire.RuleModelPrefix {
					switch action {
					case "query":
						method = "GET"
					case "delete":
						method = "DELETE"
						path += "/{id}"
					}
				}
				var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serve(w, r, action) })
				if wrap != nil {
					h = wrap(h)
				}
				mux.Handle(method+" "+path, h)
			}
		}
	}
}

func (a artifactRules) table() string {
	if a.sets {
		return "delivery_artifact_rulesets"
	}
	return "delivery_artifact_rules"
}

func (a artifactRules) serve(w http.ResponseWriter, r *http.Request, action string) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	input, err := wire.LegacyInputs(r)
	if err != nil {
		input = wire.Object{}
	}
	if id := r.PathValue("id"); id != "" {
		input["id"] = id
	}
	var out wire.Object
	if err == nil && action == "import" {
		err = a.loadRuleImport(r, input)
	}
	if err == nil {
		out, err = a.transact(r, input, action)
	}
	if err != nil {
		text := "制品规则数据操作失败"
		var invalid wire.RuleArgumentError
		if errors.As(err, &invalid) {
			text = invalid.Error()
		}
		var dbErr *pq.Error
		if errors.As(err, &dbErr) {
			switch dbErr.Code {
			case "23505":
				if a.sets {
					text = "规则组名称已存在！"
				} else {
					text = "规则名称已存在！"
				}
			case "23503":
				text = "规则组不存在！"
			}
		}
		if a.family == "model" {
			wire.Write(w, r, wire.Bad(text))
			return
		}
		out = wire.Object{"code": "201", "msg": text}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
}

func (a artifactRules) transact(r *http.Request, in wire.Object, action string) (wire.Object, error) {
	ctx := r.Context()
	readonly := action == "query"
	opts := &sql.TxOptions{}
	if readonly {
		opts.ReadOnly = true
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := a.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := wire.Object{"code": "200"}
	if a.family == "model" {
		out["message"] = "SUCCESS"
		out["data"] = []any{}
	}
	switch action {
	case "query":
		err = a.queryRules(ctx, tx, in, out)
	case "save", "update":
		err = a.saveRule(ctx, tx, in, out, wire.Actor(r), action == "update")
	case "delete":
		err = a.deleteRule(ctx, tx, in, out)
	case "import":
		err = a.importRules(ctx, tx, in, out, wire.Actor(r))
	}
	if err != nil {
		return nil, err
	}
	if !readonly && r.PathValue("project") != "" {
		err = audit.Record(ctx, tx, r.PathValue("project"), wire.Actor(r), a.family+".artifact-rule."+action, wire.Str(in["name"])+wire.Str(in["id"])+wire.Str(in["rulesetid"]))
		if err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

func (a artifactRules) projection() string {
	common := `'id',id,'name',name,'createdBy',creator,`
	if a.family == "foundation" {
		common += `'createdDate',(extract(epoch from created_at)*1000)::bigint`
	} else {
		common += `'createdTime',to_char(created_at AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI:SS'),
 'lastUpdatedTime',to_char(updated_at AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI:SS'),'lastUpdatedBy',updater`
	}
	if a.sets {
		common += `,'description',coalesce(description,'')`
	} else {
		common += `,'nameCn',name_cn,'storageRule',storage_rule,'registryRule',coalesce(registry_rule,''),'` + httpx.LegacyFieldStoreRule + `',storage_rule,'` + httpx.LegacyFieldRegistryRule + `',coalesce(registry_rule,''),'rulesetid',ruleset_id,'variable',variables::text,'variableObjects',variables`
	}
	return "jsonb_build_object(" + common + ")"
}

func (a artifactRules) queryRules(ctx context.Context, tx *sql.Tx, in, out wire.Object) error {
	number, e1 := strconv.ParseInt(wire.Str(in["pageNum"]), 10, 32)
	size, e2 := strconv.ParseInt(wire.Str(in["pageSize"]), 10, 32)
	if a.family == "foundation" {
		if number < 1 {
			number = 1
		}
		if size < 1 {
			size = 15
		}
	} else if e1 != nil || e2 != nil || number < 1 || size < 1 {
		return wire.RuleArgumentError("分页参数异常")
	}
	keys := []wire.PreparationField{{Column: "id", Key: "id"}, {Column: "name", Key: "name"}}
	if !a.sets {
		keys = append(keys, wire.PreparationField{Column: "ruleset_id", Key: "rulesetid"})
	}
	if a.family == "foundation" && !a.sets {
		keys = append(keys,
			wire.PreparationField{Column: "name_cn", Key: "nameCn"},
			wire.PreparationField{Column: "storage_rule", Key: httpx.LegacyFieldStoreRule},
			wire.PreparationField{Column: "storage_rule", Key: "storageRule"},
			wire.PreparationField{Column: "registry_rule", Key: httpx.LegacyFieldRegistryRule},
			wire.PreparationField{Column: "registry_rule", Key: "registryRule"},
		)
	}
	var args []any
	source := " FROM " + a.table() + " WHERE 1=1"
	for _, f := range keys {
		if val := wire.Str(in[f.Key]); val != "" {
			args = append(args, val)
			source += fmt.Sprintf(" AND %s=$%d", f.Column, len(args))
		}
	}
	var total int64
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+source, args...).Scan(&total); err != nil {
		return err
	}
	order := "updated_at"
	if a.family == "foundation" {
		order = "created_at"
	}
	query := "SELECT " + a.projection() + source + fmt.Sprintf(" ORDER BY %s,id LIMIT $%d OFFSET $%d", order, len(args)+1, len(args)+2)
	rows, err := tx.QueryContext(ctx, query, append(args, size, (number-1)*size)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := []json.RawMessage{}
	for rows.Next() {
		var raw json.RawMessage
		if err = rows.Scan(&raw); err != nil {
			return err
		}
		items = append(items, raw)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	page := wire.Object{"pageNum": number, "pageSize": size, "total": total}
	if a.family == "model" {
		page["totalPage"] = (total + size - 1) / size
		page["list"] = items
		out["data"] = page
	} else {
		out["data"] = items
		out["pageInfo"] = page
	}
	return nil
}

var ruleEnglish = regexp.MustCompile(`^[A-Za-z0-9 _-]{1,64}$`)
var ruleChinese = regexp.MustCompile(`^[一-龥A-Za-z0-9._-]{1,64}$`)
var rulePattern = regexp.MustCompile(`^[A-Za-z0-9_:/{}.\-]{1,512}$`)

func (a artifactRules) validate(in wire.Object) error {
	if a.sets {
		if !ruleChinese.MatchString(wire.Str(in["name"])) || utf8.RuneCountInString(wire.Str(in["description"])) > 256 {
			return wire.RuleArgumentError("规则组名称或描述无效")
		}
		return nil
	}
	if strings.TrimSpace(wire.Str(in["rulesetid"])) == "" || strings.TrimSpace(wire.Str(in["name"])) == "" || !ruleEnglish.MatchString(wire.Str(in["name"])) || !ruleChinese.MatchString(wire.Str(in["nameCn"])) {
		return wire.RuleArgumentError("规则所属规则组、英文名称和中文名称不能为空且须符合命名规则")
	}
	storageRule := wire.Str(in["storageRule"])
	if storageRule == "" {
		storageRule = wire.Str(in[httpx.LegacyFieldStoreRule])
	}
	if !rulePattern.MatchString(storageRule) {
		return wire.RuleArgumentError("对象存储规则格式错误")
	}
	regRule := wire.Str(in["registryRule"])
	if regRule == "" {
		regRule = wire.Str(in[httpx.LegacyFieldRegistryRule])
	}
	if (regRule != "" || a.family == "foundation") && !rulePattern.MatchString(regRule) {
		return wire.RuleArgumentError("镜像仓库规则格式错误")
	}
	return nil
}

func ruleVariables(v any) ([]byte, error) {
	if v == nil {
		return []byte("[]"), nil
	}
	if text, ok := v.(string); ok {
		var data []any
		if json.Unmarshal([]byte(text), &data) != nil || data == nil {
			return nil, wire.RuleArgumentError("变量列表格式错误")
		}
		v = data
	}
	list, ok := v.([]any)
	if !ok || len(list) > 200 {
		return nil, wire.RuleArgumentError("变量列表格式错误")
	}
	for _, item := range list {
		obj := wire.AsObject(item)
		if !wire.RuleVariable.MatchString(wire.Str(obj["varname"])) || !wire.RuleVariable.MatchString(wire.Str(obj["mapfield"])) || utf8.RuneCountInString(wire.Str(obj["splitrule"])) > 128 {
			return nil, wire.RuleArgumentError("变量名、映射字段或取值规则无效")
		}
	}
	return json.Marshal(list)
}

func (a artifactRules) newID() (string, error) {
	if a.family == "model" {
		return wire.NewID()
	}
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}

func (a artifactRules) saveRule(ctx context.Context, tx *sql.Tx, in, out wire.Object, user string, update bool) error {
	if err := a.validate(in); err != nil {
		return err
	}
	return a.storeRule(ctx, tx, in, out, user, update)
}

func (a artifactRules) storeRule(ctx context.Context, tx *sql.Tx, in, out wire.Object, user string, update bool) error {
	id := wire.Str(in["id"])
	var err error
	if !update {
		id, err = a.newID()
		if err != nil {
			return err
		}
	} else if id == "" {
		return wire.RuleArgumentError("缺少规则或规则组编号")
	}
	args := []any{id, user, wire.Str(in["name"])}
	var query string
	if a.sets {
		args = append(args, wire.Str(in["description"]))
		if update {
			query = `UPDATE delivery_artifact_rulesets SET updater=$2,updated_at=now(),name=$3,description=coalesce(nullif($4,''),description) WHERE id=$1`
		} else {
			query = `INSERT INTO delivery_artifact_rulesets(id,creator,updater,name,description) VALUES($1,$2,$2,$3,$4)`
		}
	} else {
		variables, e := ruleVariables(in["variable"])
		if e != nil {
			return e
		}
		storageRule := wire.Str(in["storageRule"])
		if storageRule == "" {
			storageRule = wire.Str(in[httpx.LegacyFieldStoreRule])
		}
		regRule := wire.Str(in["registryRule"])
		if regRule == "" {
			regRule = wire.Str(in[httpx.LegacyFieldRegistryRule])
		}
		args = append(args, wire.Str(in["rulesetid"]), wire.Str(in["nameCn"]), storageRule, regRule, string(variables))
		if update {
			query = `UPDATE delivery_artifact_rules SET updater=$2,updated_at=now(),name=$3,ruleset_id=$4,name_cn=$5,storage_rule=$6,registry_rule=$7,variables=$8 WHERE id=$1`
		} else {
			query = `INSERT INTO delivery_artifact_rules(id,creator,updater,name,ruleset_id,name_cn,storage_rule,registry_rule,variables) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8)`
		}
	}
	var data json.RawMessage
	err = tx.QueryRowContext(ctx, query+" RETURNING "+a.projection(), args...).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.RuleArgumentError("规则或规则组不存在！")
	}
	if err == nil && a.family == "foundation" {
		out["data"] = data
	}
	return err
}

func (a artifactRules) deleteRule(ctx context.Context, tx *sql.Tx, in, out wire.Object) error {
	id := wire.Str(in["id"])
	if id == "" {
		return wire.RuleArgumentError("缺少规则或规则组编号")
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM "+a.table()+" WHERE id=$1", id)
	if err != nil {
		return err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if a.family == "model" && deleted == 0 {
		if a.sets {
			return wire.RuleArgumentError("该规则组不存在！")
		}
		return wire.RuleArgumentError("该规则不存在！")
	}
	if a.family == "foundation" {
		if a.sets {
			out["msg"] = "delete path ruleset success"
		} else {
			out["msg"] = "delete path rule success"
		}
	}
	return nil
}

func (a artifactRules) loadRuleImport(r *http.Request, in wire.Object) error {
	kind := wire.Str(in["importType"])
	if kind == "" || wire.Str(in["rulesetid"]) == "" {
		return wire.RuleArgumentError("缺少导入方式或规则组编号")
	}
	if kind != httpx.LegacyStoreType {
		return nil
	}
	key := wire.Str(in[httpx.LegacyFieldJSONPathOnStore])
	if key == "." || !fs.ValidPath(key) {
		return wire.RuleArgumentError("规则文件路径无效")
	}
	var raw []byte
	var err error
	if a.family == "model" && a.opts.VersionSourceDir != "" {
		root, e := os.OpenRoot(a.opts.VersionSourceDir)
		if e != nil {
			return wire.RuleArgumentError("读取规则文件目录失败")
		}
		defer root.Close()
		file, e := root.Open(key)
		if e != nil {
			return wire.RuleArgumentError("读取规则文件失败")
		}
		defer file.Close()
		raw, err = io.ReadAll(io.LimitReader(file, 16<<20+1))
	} else {
		bucket := a.opts.Storage.DefaultBucket
		if a.family == "foundation" {
			bucket = wire.Str(in["bucketName"])
			if bucket == "" || wire.Str(in[httpx.LegacyFieldStoreConfigID]) == "" {
				return wire.RuleArgumentError("缺少对象存储配置或桶名称")
			}
		}
		storage := a.opts.Storage
		if a.family == "foundation" {
			config, e := LoadRepository(r.Context(), a.db, a.opts.CredentialKey, wire.Str(in[httpx.LegacyFieldStoreConfigID]))
			if e != nil {
				return e
			}
			InheritObjectStoreProtocol(&config.Store, a.opts.Storage)
			storage = config.Store
		}
		raw, err = storage.GetLimited(r.Context(), bucket, key, 16<<20)
	}
	if err != nil || len(raw) > 16<<20 {
		return wire.RuleArgumentError("读取规则文件失败，核对仓库配置、对象路径和文件大小")
	}
	var doc wire.Object
	if json.Unmarshal(raw, &doc) != nil {
		return wire.RuleArgumentError("规则文件JSON格式错误")
	}
	if a.family == "model" {
		doc = wire.AsObject(doc["data"])
		in["data"] = doc["list"]
	} else {
		in["data"] = doc["data"]
	}
	return nil
}

func (a artifactRules) importRules(ctx context.Context, tx *sql.Tx, in, out wire.Object, user string) error {
	items, ok := in["data"].([]any)
	if !ok {
		return wire.RuleArgumentError("缺少待导入的规则列表")
	}
	set := wire.Str(in["rulesetid"])
	var locked string
	err := tx.QueryRowContext(ctx, "SELECT id FROM delivery_artifact_rulesets WHERE id=$1 FOR UPDATE", set).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.RuleArgumentError("规则组不存在！")
	}
	if err != nil {
		return err
	}
	repeats := []wire.Object{}
	for _, v := range items {
		item := wire.AsObject(v)
		if item == nil {
			return wire.RuleArgumentError("规则格式错误")
		}
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_artifact_rules WHERE ruleset_id=$1 AND name=$2)", set, wire.Str(item["name"])).Scan(&exists); err != nil {
			return err
		}
		if exists {
			repeats = append(repeats, item)
			continue
		}
		item["rulesetid"] = set
		// Archived catalogs contain historical display names that the current edit form
		// no longer accepts. Preserve those names and validate the persisted identity.
		if strings.TrimSpace(wire.Str(item["name"])) == "" || utf8.RuneCountInString(wire.Str(item["name"])) > 128 {
			return wire.RuleArgumentError("导入规则缺少有效名称")
		}
		if err = a.storeRule(ctx, tx, item, wire.Object{}, user, false); err != nil {
			return err
		}
	}
	if a.family == "foundation" {
		out["repeatRules"] = repeats
	}
	return nil
}
