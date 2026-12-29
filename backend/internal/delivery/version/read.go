package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"hiops/internal/store"

	"github.com/lib/pq"
)

// 产品版本全平台共用，引入完成（ready）后谁都能看。环境权限由各接口自己判断。
const readyVersion = `status='ready'`

func validVersionID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func (s *Service) GetReadyVersion(ctx context.Context, id string) (ProductVersion, error) {
	versions, err := s.RequireReadyVersions(ctx, id)
	return versions[id], err
}

// RequireReadyVersions 在展开详情前核对全部编号，详情、对比和执行不能缺少任何版本。
func (s *Service) RequireReadyVersions(ctx context.Context, ids ...string) (map[string]ProductVersion, error) {
	return s.readVersions(ctx, ids, readRequired)
}

// ReadyVersions 用于核对现网台账。只省略缺失或未就绪的版本，读取错误必须中止规划。
func (s *Service) ReadyVersions(ctx context.Context, ids []string) (map[string]ProductVersion, error) {
	return s.readVersions(ctx, ids, readAvailable)
}

// 保留首次出现的顺序。脚本登记顺序与执行计划一致，数据库行锁另按版本编号排序。
func versionKeys(ids []string, required bool) (pq.StringArray, error) {
	keys := make(pq.StringArray, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validVersionID(id) {
			if required {
				return nil, sql.ErrNoRows
			}
			continue
		}
		if !seen[id] {
			keys = append(keys, id)
			seen[id] = true
		}
	}
	return keys, nil
}

type versionRead uint8

const (
	readRequired  versionRead = iota // 规划和执行需要完整版本。
	readAvailable                    // 核对台账时跳过未就绪的版本。
	readDetail                       // 页面详情只取元数据。
)

func (s *Service) readVersions(ctx context.Context, ids []string, mode versionRead) (map[string]ProductVersion, error) {
	required := mode != readAvailable
	keys, err := versionKeys(ids, required)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return map[string]ProductVersion{}, nil
	}
	var result map[string]ProductVersion
	err = store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		if required {
			if err := checkReady(ctx, tx, keys, false); err != nil {
				return err
			}
		}
		var err error
		result, err = loadVersions(ctx, tx, keys, mode)
		return err
	})
	return result, err
}

func checkReady(ctx context.Context, tx *sql.Tx, keys pq.StringArray, lock bool) error {
	q := `SELECT id FROM delivery_product_versions WHERE id=ANY($1) AND ` + readyVersion
	if lock {
		q += " ORDER BY id FOR SHARE"
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM ("+q+") AS selected", keys).Scan(&count); err != nil {
		return err
	}
	if count != len(keys) {
		return sql.ErrNoRows
	}
	return nil
}

// 仅在调用方已经锁定版本或刚完成引入的事务中使用。
func loadVersion(ctx context.Context, tx *sql.Tx, id string) (ProductVersion, error) {
	versions, err := loadVersions(ctx, tx, pq.StringArray{id}, readRequired)
	pv, ok := versions[id]
	if err == nil && !ok {
		return ProductVersion{}, sql.ErrNoRows
	}
	return pv, err
}

type jsonField struct{ dest any }

func (f jsonField) Scan(src any) error {
	raw, ok := src.([]byte)
	if !ok {
		return fmt.Errorf("产品版本字段格式错误 %T", src)
	}
	return json.Unmarshal(raw, f.dest)
}

func loadVersions(ctx context.Context, tx *sql.Tx, ids pq.StringArray, mode versionRead) (map[string]ProductVersion, error) {
	heads, err := store.Rows(ctx, tx, func(r *sql.Rows, p *ProductVersion) error {
		return r.Scan(&p.ID, &p.Product, &p.Name, &p.Version, &p.Description, &p.ManifestSHA256,
			pq.Array(&p.UpgradeFrom), jsonField{&p.Connections}, &p.SignedVerified, &p.SignatureAlg,
			&p.CreatedBy, &p.CreatedAt, &p.DisabledAt, &p.DisabledBy)
	}, `SELECT id,product,name,version,description,manifest_sha256,upgrade_from,connections,
 signed_verified,signature_alg,created_by,created_at,disabled_at,disabled_by
 FROM delivery_product_versions WHERE id=ANY($1) AND `+readyVersion, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ProductVersion, len(heads))
	if len(heads) == 0 {
		return out, nil
	}
	batch := versionBatch{ids: make(pq.StringArray, len(heads)), byID: make(map[string]*ProductVersion, len(heads)), mode: mode}
	for i := range heads {
		batch.ids[i] = heads[i].ID
		batch.byID[heads[i].ID] = &heads[i]
	}
	for _, read := range []func(context.Context, *sql.Tx) error{batch.services, batch.parameters, batch.scripts, batch.artifacts, batch.files} {
		if err := read(ctx, tx); err != nil {
			return nil, err
		}
	}
	for _, p := range heads {
		out[p.ID] = p
	}
	return out, nil
}

// 每张明细表只查一次，且只读本次已确认可见的版本。
type versionBatch struct {
	ids  pq.StringArray
	byID map[string]*ProductVersion
	mode versionRead
}

func singleVersion(id string, pv *ProductVersion) versionBatch {
	return versionBatch{ids: pq.StringArray{id}, byID: map[string]*ProductVersion{id: pv}}
}

func (b versionBatch) read(ctx context.Context, tx *sql.Tx, query string, scan func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query, b.ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (b versionBatch) services(ctx context.Context, tx *sql.Tx) error {
	doc := "template_doc"
	if b.mode == readDetail {
		doc = "'{}'::jsonb"
	}
	return b.read(ctx, tx, `SELECT version_id,service_name,app,tier,depends_on,deploy_mode,template_ref,`+doc+`,
 artifact_refs,default_replicas,default_spec,deploy_timeout_seconds,failure_policy,checks,
 connection_name,sql_file,sql_rollback_file,sql_version,container_manifest
 FROM delivery_version_services WHERE version_id=ANY($1) ORDER BY version_id,position,service_name`, func(r *sql.Rows) error {
		var id string
		var v ServiceSpec
		if err := r.Scan(&id, &v.Name, &v.App, &v.Tier, pq.Array(&v.DependsOn), &v.DeployMode, &v.TemplateRef, &v.TemplateDoc,
			pq.Array(&v.ArtifactRefs), &v.DefaultReplicas, jsonField{&v.DefaultSpec}, &v.DeployTimeoutSeconds,
			jsonField{&v.FailurePolicy}, jsonField{&v.Checks}, &v.Connection, &v.SQLFile, &v.SQLRollbackFile, &v.SQLVersion, &v.ContainerManifest); err != nil {
			return err
		}
		b.byID[id].Services = append(b.byID[id].Services, v)
		return nil
	})
}

func (b versionBatch) parameters(ctx context.Context, tx *sql.Tx) error {
	return b.read(ctx, tx, `SELECT version_id,param_key,scope,service_name,param_type,required,default_value,sensitive,description
 FROM delivery_version_params WHERE version_id=ANY($1) ORDER BY version_id,scope,service_name,param_key`, func(r *sql.Rows) error {
		var id string
		var p ParamDefinition
		if err := r.Scan(&id, &p.Key, &p.Scope, &p.Service, &p.Type, &p.Required, &p.DefaultValue, &p.Sensitive, &p.Description); err != nil {
			return err
		}
		p.Sensitive = p.IsSensitive()
		b.byID[id].Parameters = append(b.byID[id].Parameters, p)
		return nil
	})
}

func (b versionBatch) scripts(ctx context.Context, tx *sql.Tx) error {
	body := "content"
	if b.mode == readDetail {
		body = "''"
	}
	return b.read(ctx, tx, `SELECT version_id,script_name,service_name,action,script_type,script_path,`+body+`,sha256,params
 FROM delivery_version_scripts WHERE version_id=ANY($1) ORDER BY version_id,service_name COLLATE "C",script_name`, func(r *sql.Rows) error {
		var id string
		var s ScriptEntry
		if err := r.Scan(&id, &s.Name, &s.Service, &s.Action, &s.Type, &s.Path, &s.Content, &s.SHA256, pq.Array(&s.Params)); err != nil {
			return err
		}
		b.byID[id].Scripts = append(b.byID[id].Scripts, s)
		return nil
	})
}

func (b versionBatch) artifacts(ctx context.Context, tx *sql.Tx) error {
	return b.read(ctx, tx, `SELECT version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,pathname,tag_info,sha256,size_bytes,transferred
 FROM delivery_version_artifacts WHERE version_id=ANY($1) ORDER BY version_id,service_name,artifact_id`, func(r *sql.Rows) error {
		var id string
		var a ArtifactEntry
		if err := r.Scan(&id, &a.ID, &a.Type, &a.Name, &a.ServiceName, &a.Version, &a.Path, &a.Pathname, &a.TagInfo, &a.ChecksumSHA256, &a.Size, &a.Transferred); err != nil {
			return err
		}
		b.byID[id].Artifacts = append(b.byID[id].Artifacts, a)
		return nil
	})
}

func (b versionBatch) files(ctx context.Context, tx *sql.Tx) error {
	paths := map[[3]string]string{}
	for id, pv := range b.byID {
		for i := range pv.Services {
			svc := &pv.Services[i]
			for _, ref := range svc.files() {
				if ref.path != "" {
					paths[[3]string{id, svc.Name, ref.kind}] = ref.path
				}
			}
		}
	}
	err := b.read(ctx, tx, `SELECT id,version_id,service_name,kind,rel_path,sha256,octet_length(content)
 FROM delivery_version_files WHERE version_id=ANY($1) ORDER BY version_id,service_name,kind`, func(r *sql.Rows) error {
		var f VersionFile
		if err := r.Scan(&f.ID, &f.VersionID, &f.ServiceName, &f.Kind, &f.RelPath, &f.SHA256, &f.SizeBytes); err != nil {
			return err
		}
		key := [3]string{f.VersionID, f.ServiceName, f.Kind}
		if path, ok := paths[key]; !ok || path != f.RelPath || !sha256HexPattern.MatchString(f.SHA256) {
			return fmt.Errorf("版本 %s 的服务 %s 的 %s 文件与清单不符", f.VersionID, f.ServiceName, f.Kind)
		}
		delete(paths, key)
		b.byID[f.VersionID].Files = append(b.byID[f.VersionID].Files, f)
		return nil
	})
	if err != nil {
		return err
	}
	for key := range paths {
		return fmt.Errorf("版本 %s 的服务 %s 缺少 %s 文件", key[0], key[1], key[2])
	}
	return nil
}
