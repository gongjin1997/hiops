package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/store"

	"github.com/lib/pq"
)

func validVersionID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func (s *Service) GetVersion(ctx context.Context, id string) (ProductVersion, error) {
	versions, err := s.RequireVersions(ctx, id)
	return versions[id], err
}

// RequireVersions 在展开详情前核对全部编号，详情、对比和执行不能缺少任何版本。
func (s *Service) RequireVersions(ctx context.Context, ids ...string) (map[string]ProductVersion, error) {
	return s.readVersions(ctx, ids, readRequired)
}

// AvailableVersions 用于核对现网台账。只省略缺失的版本，读取错误必须中止规划。
func (s *Service) AvailableVersions(ctx context.Context, ids []string) (map[string]ProductVersion, error) {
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
	readAvailable                    // 核对台账时跳过缺失版本。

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
			if err := checkVersions(ctx, tx, keys, false); err != nil {
				return err
			}
		}
		var err error
		result, err = loadVersions(ctx, tx, keys)
		return err
	})
	return result, err
}

func checkVersions(ctx context.Context, tx *sql.Tx, keys pq.StringArray, lock bool) error {
	q := `SELECT id FROM delivery_product_versions WHERE id=ANY($1)`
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
	versions, err := loadVersions(ctx, tx, pq.StringArray{id})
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

func loadVersions(ctx context.Context, tx *sql.Tx, ids pq.StringArray) (map[string]ProductVersion, error) {
	heads, err := store.Rows(ctx, tx, func(r *sql.Rows, p *ProductVersion) error {
		return r.Scan(&p.ID, &p.Product, &p.Name, &p.Version, &p.Description, &p.ManifestSHA256,
			pq.Array(&p.UpgradeFrom), jsonField{&p.Connections}, &p.SignedVerified, &p.SignatureAlg,
			&p.CreatedBy, &p.CreatedAt, &p.DisabledAt, &p.DisabledBy)
	}, `SELECT id,product,name,version,description,manifest_sha256,upgrade_from,connections,
 signed_verified,signature_alg,`+store.PersonName("created_by")+`,created_at,disabled_at,`+store.PersonName("disabled_by")+`
 FROM delivery_product_versions WHERE id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ProductVersion, len(heads))
	if len(heads) == 0 {
		return out, nil
	}
	batch := versionBatch{ids: make(pq.StringArray, len(heads)), byID: make(map[string]*ProductVersion, len(heads))}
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
}

func singleVersion(id string, pv *ProductVersion) versionBatch {
	return versionBatch{ids: pq.StringArray{id}, byID: map[string]*ProductVersion{id: pv}}
}

func (b versionBatch) services(ctx context.Context, tx *sql.Tx) error {
	return store.EachRow(ctx, tx, func(r *sql.Rows) error {
		var id string
		var v ServiceSpec
		if err := r.Scan(&id, &v.Name, &v.App, &v.Tier, pq.Array(&v.DependsOn), &v.DeployMode, &v.TemplateRef, &v.TemplateDoc,
			pq.Array(&v.ArtifactRefs), &v.DefaultReplicas, jsonField{&v.DefaultSpec}, &v.DeployTimeoutSeconds,
			jsonField{&v.FailurePolicy}, jsonField{&v.Checks}, &v.Connection, &v.SQLFile, &v.SQLRollbackFile, &v.SQLVersion, &v.ContainerManifest); err != nil {
			return err
		}
		b.byID[id].Services = append(b.byID[id].Services, v)
		return nil
	}, `SELECT version_id,service_name,app,tier,depends_on,deploy_mode,template_ref,template_doc,
 artifact_refs,default_replicas,default_spec,deploy_timeout_seconds,failure_policy,checks,
 connection_name,sql_file,sql_rollback_file,sql_version,container_manifest
 FROM delivery_version_services WHERE version_id=ANY($1) ORDER BY version_id,position,service_name`, b.ids)
}

func (b versionBatch) parameters(ctx context.Context, tx *sql.Tx) error {
	return store.EachRow(ctx, tx, func(r *sql.Rows) error {
		var id string
		var p ParamDefinition
		if err := r.Scan(&id, &p.Key, &p.Scope, &p.Service, &p.TargetKind, &p.Type, &p.Required, &p.DefaultValue, &p.Sensitive, &p.Description); err != nil {
			return err
		}
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		p.Sensitive = p.IsSensitive()
		b.byID[id].Parameters = append(b.byID[id].Parameters, p)
		return nil
	}, `SELECT version_id,param_key,scope,service_name,target_kind,param_type,required,default_value,sensitive,description
 FROM delivery_version_params WHERE version_id=ANY($1) ORDER BY version_id,scope,service_name,param_key`, b.ids)
}

func (b versionBatch) scripts(ctx context.Context, tx *sql.Tx) error {
	return store.EachRow(ctx, tx, func(r *sql.Rows) error {
		var id string
		var s ScriptEntry
		var valid bool
		if err := r.Scan(&id, &s.Name, &s.Service, &s.Action, &s.Type, &s.Path, &s.FileID, &s.SHA256, pq.Array(&s.Params), pq.Array(&s.referenced), &s.SizeBytes, &valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("版本脚本 %s 为空或摘要与登记不符", s.Name)
		}
		b.byID[id].Scripts = append(b.byID[id].Scripts, s)
		return nil
	}, `SELECT s.version_id,s.script_name,s.service_name,s.action,s.script_type,s.script_path,s.file_id,s.sha256,s.params,s.referenced_params,
 f.size_bytes,f.text_nonblank AND f.sha256=lower(s.sha256) AND f.published_at IS NOT NULL
 FROM delivery_version_scripts s JOIN artifact_files f ON f.id=s.file_id
 WHERE s.version_id=ANY($1) ORDER BY s.version_id,s.service_name COLLATE "C",s.script_name`, b.ids)
}

func (b versionBatch) artifacts(ctx context.Context, tx *sql.Tx) error {
	return store.EachRow(ctx, tx, func(r *sql.Rows) error {
		var id string
		var a ArtifactEntry
		if err := r.Scan(&id, &a.ID, &a.Type, &a.Name, &a.ServiceName, &a.Version, &a.ImageDigest, &a.Path, &a.ChecksumSHA256, &a.Size); err != nil {
			return err
		}
		b.byID[id].Artifacts = append(b.byID[id].Artifacts, a)
		return nil
	}, `SELECT version_id,artifact_id,artifact_type,name,service_name,artifact_version,image_digest,rel_path,sha256,size_bytes
 FROM delivery_version_artifacts a JOIN artifact_files f ON f.id=a.file_id WHERE version_id=ANY($1) ORDER BY version_id,service_name,artifact_id`, b.ids)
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
	err := store.EachRow(ctx, tx, func(r *sql.Rows) error {
		var f VersionFile
		if err := r.Scan(&f.ID, &f.VersionID, &f.ServiceName, &f.Kind, &f.RelPath, &f.SHA256, &f.SizeBytes, &f.FileID); err != nil {
			return err
		}
		key := [3]string{f.VersionID, f.ServiceName, f.Kind}
		if path, ok := paths[key]; !ok || path != f.RelPath || !agentproto.ValidSHA256(f.SHA256) {
			return fmt.Errorf("版本 %s 的服务 %s 的 %s 文件与清单不符", f.VersionID, f.ServiceName, f.Kind)
		}
		delete(paths, key)
		b.byID[f.VersionID].Files = append(b.byID[f.VersionID].Files, f)
		return nil
	}, `SELECT v.id,v.version_id,v.service_name,v.kind,v.rel_path,f.sha256,f.size_bytes,f.id
 FROM delivery_version_files v JOIN artifact_files f ON f.id=v.file_id
 WHERE v.version_id=ANY($1) AND f.text_utf8 AND f.size_bytes>0 AND f.published_at IS NOT NULL
 ORDER BY v.version_id,v.service_name,v.kind`, b.ids)
	if err != nil {
		return err
	}
	for key := range paths {
		return fmt.Errorf("版本 %s 的服务 %s 缺少 %s 文件", key[0], key[1], key[2])
	}
	return nil
}
