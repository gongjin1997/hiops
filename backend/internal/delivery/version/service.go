package version

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// Options configures the Product Version service (P5-16).
type Options struct {
	DB                *sql.DB
	KitRoot           string // Platform delivery.kit_root (HIOPS_DELIVERY_KIT_ROOT)
	ArtifactStoreRoot string // Version artifact storage directory (defaults to SoftwarePackageRoot)
	Routes            *httpx.RouteRegistry

	AccountAdmin func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ActorAuth    func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ProjectAuth  httpx.ProjectAuth

	// OnBeforeCopyArtifact is an optional test hook invoked before copying each artifact in ImportManifestV2 (B16).
	OnBeforeCopyArtifact func(index int, a ArtifactEntry) error
}

// Service manages immutable platform-scoped product versions,
// streaming artifact verification/transfer, version diffing, unified software_artifacts
// registration, and environment script registration.
type Service struct{ Options }

func NewService(opts Options) *Service { return &Service{opts} }

func cleanSourcePath(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "请填写交付目录或清单的相对路径"
	}
	if !kitPath(trimmed) || utf8.RuneCountInString(trimmed) > 512 {
		return "", "相对路径无效，请填写交付源目录中 512 字以内的相对路径"
	}
	return trimmed, ""
}

func validateImportPlatformRequest(req ImportRequest) (string, ed25519.PublicKey, httpx.FieldErrors) {
	var fe httpx.FieldErrors
	rel, pathMsg := cleanSourcePath(req.SourcePath)
	if pathMsg != "" {
		fe.Add("sourcePath", pathMsg)
	}
	var pubKey ed25519.PublicKey
	if rawKey := strings.TrimSpace(req.PublicKeyBase64); rawKey != "" {
		decoded, decErr := base64.StdEncoding.DecodeString(rawKey)
		if decErr != nil || len(decoded) != ed25519.PublicKeySize {
			fe.Add("publicKeyBase64", "签名公钥不是有效的 Ed25519 公钥")
		} else {
			pubKey = ed25519.PublicKey(decoded)
		}
	}
	return rel, pubKey, fe
}

const errVersionExists = httpx.Rejection("产品版本已存在（版本不可变，禁止覆盖）")

const (
	errNoKitRoot   = httpx.Rejection("平台尚未配置交付源目录（delivery.kit_root）")
	errOpenKitRoot = httpx.Rejection("无法打开交付源目录，请检查目录是否存在及读取权限")
)

func (s *Service) openKitRoot() (*os.Root, error) {
	if strings.TrimSpace(s.KitRoot) == "" {
		return nil, errNoKitRoot
	}
	root, err := os.OpenRoot(s.KitRoot)
	if err != nil {
		return nil, errOpenKitRoot
	}
	return root, nil
}

// ImportManifestV2 imports an immutable platform-level Product Version from KitRoot:
//  1. Validates Manifest v2 structure, service DAG, mandatory SHA-256, optional Ed25519 signature;
//  2. Loads & validates scripts and templates (checking every template ${VAR} is declared);
//  3. Stream-verifies and copies EVERY artifact O(1) RAM with configurable size cap (1-byte tamper rejected!);
//  4. Persists immutable delivery_product_versions + child tables.
func (s *Service) ImportManifestV2(ctx context.Context, req ImportRequest, actorID, actorName, actorType string) (ProductVersion, error) {
	source, parsedKey, fe := validateImportPlatformRequest(req)
	if fe.Any() {
		return ProductVersion{}, fe.Err()
	}
	kitRoot, err := s.openKitRoot()
	if err != nil {
		return ProductVersion{}, err
	}
	defer kitRoot.Close()
	storeBase := strings.TrimSpace(s.ArtifactStoreRoot)
	if storeBase == "" {
		return ProductVersion{}, httpx.Rejection("未配置版本制品库目录（software.package_root）")
	}

	dir, file, err := kitSource(kitRoot, source)
	if err != nil {
		return ProductVersion{}, err
	}
	prodRoot, err := kitRoot.OpenRoot(filepath.FromSlash(dir))
	if err != nil {
		return ProductVersion{}, fmt.Errorf("无法打开产品版本目录: %w", err)
	}
	defer prodRoot.Close()
	var rawManifest []byte
	if file != "" {
		rawManifest, err = readKitText(prodRoot, file, maxVersionFileBytes)
	} else {
		if req.RequireSignature || len(parsedKey) > 0 {
			return ProductVersion{}, httpx.Rejection("校验签名需要已签名的 manifest-v2.json 或具体的清单文件路径")
		}
		rawManifest, err = s.directoryManifest(ctx, prodRoot, dir)
	}
	if err != nil {
		return ProductVersion{}, err
	}

	manifest, manifestDigest, signedVerified, err := ParseAndValidateManifestV2(rawManifest, parsedKey, req.RequireSignature)
	if err != nil {
		return ProductVersion{}, err
	}

	// 引入时读取清单旁的脚本、SQL 和容器清单。之后只使用版本库中冻结的内容。
	versionFiles, err := manifest.loadFiles(prodRoot)
	if err != nil {
		return ProductVersion{}, err
	}

	actor := registrationActor{actorID, actorName, actorType}
	// Both phases and recovery use the same PostgreSQL session and store lock.
	lock, err := s.lockImport(ctx, storeBase, manifest.Product, manifest.Version)
	if errors.Is(err, errImportBusy) {
		return ProductVersion{}, fmt.Errorf("产品版本 %s@%s %w", manifest.Product, manifest.Version, err)
	}
	if err != nil {
		return ProductVersion{}, err
	}
	defer lock.close()
	cleanedStale, err := lock.recoverImport(ctx, "")
	if err != nil {
		return ProductVersion{}, err
	}

	// B16 #1: Phase 1 — Reserve unique version row in DB with status='importing' FIRST
	// so duplicate versions fail BEFORE copying any file on disk!
	verID := store.UID()
	connectionsJSON, _ := json.Marshal(manifest.Connections)
	if len(manifest.Connections) == 0 {
		connectionsJSON = []byte("[]")
	}
	tx1, err := lock.conn.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx1.Rollback()
	if err := store.RequireOne(tx1.ExecContext(ctx, `INSERT INTO delivery_product_versions(
 id, product, name, version, status, description,
 manifest_sha256, manifest_json, upgrade_from, connections, signature, signature_alg, signed_verified, created_by
) VALUES($1,$2,$3,$4,'importing',$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		verID, manifest.Product, manifest.Name, manifest.Version, manifest.Description,
		manifestDigest, rawManifest, store.TextList(manifest.UpgradeFrom), connectionsJSON, manifest.Signature, manifest.SignatureAlg, signedVerified, actorID,
	)); err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return ProductVersion{}, errVersionExists
		}
		return ProductVersion{}, err
	}
	if err := lock.checkTarget(); err != nil {
		return ProductVersion{}, err
	}
	if err := lock.claim(verID); err != nil {
		return ProductVersion{}, err
	}
	if err := tx1.Commit(); err != nil {
		return ProductVersion{}, err
	}

	finalDir := filepath.Join(storeBase, "versions", manifest.Product, manifest.Version)
	defer func() {
		if lock.conn != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, e := lock.recoverImport(cleanup, verID); e != nil {
				slog.Warn("版本引入失败，保留现场供启动或重试时恢复", "id", verID, "error", e)
			}
		}
	}()
	if err := lock.stage(verID); err != nil {
		return ProductVersion{}, err
	}

	if err := s.stageArtifacts(ctx, prodRoot, lock, verID, &manifest); err != nil {
		return ProductVersion{}, err
	}

	// Begin phase two on the owning session before touching the shared target.
	tx, err := lock.conn.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx.Rollback()
	if err := actor.lock(ctx, tx, "", perm.PermSystemIntegrationWrite); err != nil {
		return ProductVersion{}, err
	}
	if err := lock.publish(ctx, tx, verID); err != nil {
		return ProductVersion{}, err
	}

	if err := manifest.insertRows(ctx, tx, verID, finalDir, versionFiles); err != nil {
		return ProductVersion{}, err
	}
	if err := tx.QueryRowContext(ctx, `UPDATE delivery_product_versions SET status='ready'
WHERE id=$1 AND status='importing' RETURNING id`, verID).Scan(&verID); err != nil {
		return ProductVersion{}, err
	}
	imported, err := loadVersion(ctx, tx, verID)
	if err != nil {
		return ProductVersion{}, err
	}
	if err := lock.verifyOwner(verID); err != nil {
		return ProductVersion{}, err
	}
	if err := lock.verifyDirectory(filepath.Join(manifest.Product, manifest.Version), verID); err != nil {
		return ProductVersion{}, err
	}
	event := actor.event("", "product_version.import", verID, map[string]any{
		"product":        manifest.Product,
		"version":        manifest.Version,
		"manifestSha256": manifestDigest,
		"signedVerified": signedVerified,
		"services":       len(manifest.Services),
		"artifacts":      len(manifest.Artifactory),
		"scripts":        len(manifest.Scripts),
	})
	if err := audit.RecordPlatform(ctx, tx, event); err != nil {
		return ProductVersion{}, fmt.Errorf("未能登记版本引入审计: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProductVersion{}, err
	}
	// A completed directory is never eligible for crash recovery, even if a
	// stale database snapshot is restored against the same store.
	if err := lock.root.Remove(filepath.Join(manifest.Product, manifest.Version, lock.marker(verID))); err != nil {
		slog.Warn("版本已引入，移除暂存标记失败", "id", verID, "error", err)
	}
	lock.close()
	if cleanedStale {
		imported.Notice = "上次引入未完成，已清理"
	}
	return imported, nil
}

// Each non-empty manifest section is one COPY on the publishing transaction.
// Text and JSON travel as text, so the driver never encodes them as bytea.
func (m *ManifestV2) insertRows(ctx context.Context, tx *sql.Tx, versionID, dir string, files []VersionFile) error {
	if err := store.CopyRows(ctx, tx, "delivery_version_services", []string{
		"id", "version_id", "service_name", "app", "tier", "depends_on", "deploy_mode", "template_ref", "template_doc",
		"artifact_refs", "default_replicas", "default_spec", "deploy_timeout_seconds", "failure_policy", "checks",
		"connection_name", "sql_file", "sql_rollback_file", "sql_version", "container_manifest", "position",
	}, m.Services, func(pos int, svc ServiceSpec) ([]any, error) {
		if svc.DefaultSpec == nil {
			svc.DefaultSpec = map[string]string{}
		}
		if svc.Checks == nil {
			svc.Checks = []CheckSpec{}
		}
		spec, _ := json.Marshal(svc.DefaultSpec)
		policy, _ := json.Marshal(svc.FailurePolicy)
		checks, _ := json.Marshal(svc.Checks)
		return []any{
			store.UID(), versionID, svc.Name, svc.App, svc.Tier, store.TextList(svc.DependsOn), svc.DeployMode, svc.TemplateRef, cmp.Or(string(svc.TemplateDoc), "{}"),
			store.TextList(svc.ArtifactRefs), svc.DefaultReplicas, string(spec), svc.DeployTimeoutSeconds, string(policy), string(checks),
			svc.Connection, svc.SQLFile, svc.SQLRollbackFile, svc.SQLVersion, svc.ContainerManifest, pos,
		}, nil
	}); err != nil {
		return err
	}
	if err := store.CopyRows(ctx, tx, "delivery_version_params", []string{
		"id", "version_id", "param_key", "scope", "service_name", "target_kind", "param_type", "required", "default_value", "sensitive", "description",
	}, m.Parameters, func(_ int, p ParamDefinition) ([]any, error) {
		return []any{store.UID(), versionID, p.Key, p.Scope, p.Service, p.TargetKind, p.Type, p.Required, p.DefaultValue, p.IsSensitive(), p.Description}, nil
	}); err != nil {
		return err
	}
	if err := store.CopyRows(ctx, tx, "delivery_version_scripts", []string{
		"id", "version_id", "script_name", "service_name", "action", "script_type", "script_path", "content", "sha256", "params",
	}, m.Scripts, func(_ int, sc ScriptEntry) ([]any, error) {
		return []any{store.UID(), versionID, sc.Name, sc.Service, sc.Action, sc.Type, sc.Path, sc.Content, sc.SHA256, store.TextList(sc.Params)}, nil
	}); err != nil {
		return err
	}
	if err := store.CopyRows(ctx, tx, "delivery_version_artifacts", []string{
		"id", "version_id", "artifact_id", "artifact_type", "name", "service_name", "artifact_version", "rel_path", "sha256", "size_bytes", "storage_location",
	}, m.Artifactory, func(i int, a ArtifactEntry) ([]any, error) {
		return []any{store.UID(), versionID, a.ID, a.Type, a.Name, a.ServiceName, a.Version, a.Path, a.ChecksumSHA256, a.Size, filepath.Join(dir, artifactFile(i))}, nil
	}); err != nil {
		return err
	}
	return store.CopyRows(ctx, tx, "delivery_version_files", []string{
		"id", "version_id", "service_name", "kind", "rel_path", "sha256", "content",
	}, files, func(_ int, f VersionFile) ([]any, error) {
		return []any{f.ID, versionID, f.ServiceName, f.Kind, f.RelPath, f.SHA256, f.Content}, nil
	})
}

// 暂存和入库均按版本内序号定位文件，制品名称和标识只作业务元数据。
func artifactFile(i int) string { return fmt.Sprintf("artifact-%d", i) }

func (s *Service) stageArtifacts(ctx context.Context, src *os.Root, lock *importLock, id string, manifest *ManifestV2) error {
	stage, err := lock.root.OpenRoot(filepath.Join(".staging", id))
	if err != nil {
		return err
	}
	defer stage.Close()
	var buf []byte
	if len(manifest.Artifactory) > 0 {
		buf = make([]byte, artifactBufferSize)
	}
	templates := make(map[string][]*ServiceSpec)
	for i := range manifest.Services {
		svc := &manifest.Services[i]
		if svc.TemplateRef != "" {
			ref := "art-" + svc.TemplateRef
			templates[ref] = append(templates[ref], svc)
		}
	}
	for i := range manifest.Artifactory {
		if err := ctx.Err(); err != nil {
			return err
		}
		a := &manifest.Artifactory[i]
		if s.OnBeforeCopyArtifact != nil {
			if err := s.OnBeforeCopyArtifact(i, *a); err != nil {
				return err
			}
		}
		if err := a.copyVerified(ctx, src, stage, artifactFile(i), buf); err != nil {
			return err
		}
		consumers := templates[a.ID]
		if len(consumers) == 0 {
			continue
		}
		if a.Size > maxVersionFileBytes {
			return httpx.Rejection(fmt.Sprintf("模板制品 %s 超过 8 MiB", a.ID))
		}
		raw, err := stage.ReadFile(artifactFile(i))
		if err != nil {
			return fmt.Errorf("读取模板制品 %s 失败: %w", a.ID, err)
		}
		if err = prepareBundle(ctx, raw, manifest, consumers); err != nil {
			return httpx.Rejection(fmt.Sprintf("模板制品 %s 无效，%s", a.ID, err))
		}
	}
	if err := manifest.validateCheckTargets(); err != nil {
		return err
	}
	return manifest.validateScriptRules()
}

// LoadVersionFileContent reads one immutable file (sql / sql_rollback / container_manifest)
// from delivery_version_files and re-verifies its SHA-256 integrity (B16 #5).
func LoadVersionFileContent(ctx context.Context, db *sql.DB, versionID, serviceName, kind string) (relPath, content, digest string, err error) {
	if db == nil {
		return "", "", "", errors.New("版本库数据库连接不可用")
	}
	versionID = strings.TrimSpace(versionID)
	serviceName = strings.TrimSpace(serviceName)
	kind = strings.TrimSpace(kind)
	if versionID == "" || serviceName == "" || kind == "" {
		return "", "", "", errors.New("读取版本库文件缺少 versionId / serviceName / kind")
	}
	if err := db.QueryRowContext(ctx, `SELECT rel_path, content, sha256
FROM delivery_version_files
WHERE version_id=$1 AND service_name=$2 AND kind=$3`, versionID, serviceName, kind).Scan(&relPath, &content, &digest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", fmt.Errorf("版本库中缺少服务 %s 的 %s 文件（versionId=%s）", serviceName, kind, versionID)
		}
		return "", "", "", err
	}
	got, err := checkVersionFileDigest(relPath, kind, content, digest)
	if err != nil {
		return "", "", "", err
	}
	return relPath, content, got, nil
}

func checkVersionFileDigest(relPath, kind, content, digest string) (string, error) {
	got := store.SHA256Hex([]byte(content))
	if !strings.EqualFold(got, strings.TrimSpace(digest)) {
		return "", fmt.Errorf("版本库文件 %s（%s）摘要校验失败（期望 %s，实际 %s）", relPath, kind, digest, got)
	}
	return got, nil
}

var versionFields = `id,product,name,version,description,
 manifest_sha256,upgrade_from,signed_verified,signature_alg,` + store.PersonName("created_by") + ` AS created_by,created_at,disabled_at`

// 列表与停用回执使用同一组字段，在同一条语句里汇总本页服务数。
func queryVersions(ctx context.Context, db store.Queryer, page string, args []any, inventoryEnv string, runs bool) ([]ProductVersionListItem, error) {
	query := `WITH page AS (` + page + `), counts AS (
 SELECT s.version_id, count(*) AS service_count
 FROM delivery_version_services s JOIN page p ON p.id=s.version_id
 GROUP BY s.version_id
 )`
	// No join to a restricted source when the corresponding permission is
	// absent. The platform query has no dependency on environment tables.
	columns, joins, upgrade := "NULL::bigint, NULL::boolean", "", "NULL::boolean"
	envArg := fmt.Sprintf("$%d", len(args)+1)
	if inventoryEnv != "" {
		args = append(args, inventoryEnv)
		query += `, live AS (
 SELECT p.id, count(DISTINCT l.service_name) AS deployed
 FROM page p JOIN delivery_live_inventory l
   ON l.environment_id=` + envArg + ` AND l.product=p.product AND l.version_id=p.id AND l.version=p.version
 JOIN delivery_version_services s ON s.version_id=p.id AND s.service_name=l.service_name
 WHERE l.running_replicas>0
   AND btrim(l.target_key)<>'' AND btrim(l.service_name)<>''
 GROUP BY p.id
 )`
		upgrade = upgradeAllowedSQL(envArg)
		columns = "live.deployed, NULL::boolean"
		joins = " LEFT JOIN live ON live.id=p.id"
	}
	if runs {
		// Use each item's actual destination, including mixed-version
		// rollbacks. A draft, verify run or manual removal is not a deploy.
		query += `, active AS (
 SELECT DISTINCT p.id
 FROM page p JOIN delivery_v2_plan_items i ON i.environment_id=` + envArg + ` AND i.to_version_id=p.id AND i.to_version=p.version
 JOIN delivery_version_services s ON s.version_id=p.id AND s.service_name=i.service_name
 JOIN delivery_v2_projects j ON j.id=i.project_id AND j.environment_id=i.environment_id AND j.product=p.product
 JOIN exec_runs r ON r.id=j.execution_run_id AND r.id=i.execution_id AND r.environment_id=j.environment_id AND r.source_ref=j.id
 JOIN exec_steps st ON st.run_id=r.id AND st.id=i.execution_step_id
 WHERE j.status='running' AND j.scenario IN ('deploy','upgrade','scaleOut','rollback')
   AND r.kind='delivery_plan' AND (r.service_name='' OR r.service_name=p.product) AND r.status IN ('pending','running') AND r.finished_at IS NULL
   AND i.execution_id<>'' AND i.execution_step_id<>'' AND btrim(i.target_key)<>''
   AND st.status IN ('pending','running') AND st.finished_at IS NULL
   AND i.action IN ('install','upgrade','scale_out','rollback') AND NOT i.waived
   AND i.execution_status IN ('pending','running') AND i.finished_at IS NULL
 )`
		columns = "live.deployed, active.id IS NOT NULL"
		joins += " LEFT JOIN active ON active.id=p.id"
	}
	return store.Rows(ctx, db, func(row *sql.Rows, pv *ProductVersionListItem) error {
		var deployed sql.NullInt64
		var deploying sql.NullBool
		if err := row.Scan(&pv.ID, &pv.Product, &pv.Name, &pv.Version, &pv.Description,
			&pv.ManifestSHA256, pq.Array(&pv.UpgradeFrom), &pv.SignedVerified, &pv.SignatureAlg, &pv.CreatedBy,
			&pv.CreatedAt, &pv.DisabledAt, &pv.ServiceCount, &deployed, &deploying, &pv.UpgradeAllowed); err != nil {
			return err
		}
		if inventoryEnv != "" {
			pv.Deployment = &VersionDeployment{DeployedServiceCount: deployed.Int64}
			if deploying.Valid {
				pv.Deployment.Deploying = &deploying.Bool
			}
		}
		return nil
	}, query+`
 SELECT p.*, coalesce(c.service_count,0), `+columns+`, `+upgrade+`
 FROM page p LEFT JOIN counts c ON c.version_id=p.id`+joins+`
 ORDER BY p.created_at DESC, p.id COLLATE "C" DESC`, args...)
}

// TemplateDigest 绑定版本库中的模板内容。计划和版本对比使用同一摘要。
func (s ServiceSpec) TemplateDigest() string {
	ref, doc := strings.TrimSpace(s.TemplateRef), strings.TrimSpace(string(s.TemplateDoc))
	if doc == "{}" || doc == "null" {
		doc = ""
	}
	if ref == "" && doc == "" {
		return ""
	}
	data, _ := json.Marshal([2]string{ref, doc})
	return store.SHA256Hex(data)
}

// 文件摘要来自已核对的版本库记录。版本号独立参与比较，不能代替文件内容。
func ComputeServiceComponentDigests(pv ProductVersion) map[string]ServiceComponentDigests {
	artifacts := make(map[string]string, len(pv.Artifacts))
	for _, a := range pv.Artifacts {
		artifacts[a.ID] = a.definition()
	}
	files := make(map[[2]string]string, len(pv.Files))
	for _, f := range pv.Files {
		files[[2]string{f.ServiceName, f.Kind}] = f.SHA256
	}
	scripts := make(map[string][]string)
	for _, sc := range pv.Scripts {
		scripts[sc.Service] = append(scripts[sc.Service], scriptDefinition(sc))
	}

	// 所有输入都由字符串、整数、布尔值、数组与字符串映射组成。
	// JSON 保留字段边界并按键排序，规格值中的换行也属于值本身。
	digest := func(v any) string {
		data, _ := json.Marshal(v)
		return store.SHA256Hex(data)
	}
	out := make(map[string]ServiceComponentDigests, len(pv.Services))
	for _, sv := range pv.Services {
		d := ServiceComponentDigests{
			DeployMode: strings.TrimSpace(sv.DeployMode), SQLVersion: sv.SQLVersion,
			SQLDigest:               files[[2]string{sv.Name, "sql"}],
			SQLRollbackDigest:       files[[2]string{sv.Name, "sql_rollback"}],
			ContainerManifestDigest: files[[2]string{sv.Name, "container_manifest"}],
		}
		d.TemplateDigest = sv.TemplateDigest()
		if len(sv.ArtifactRefs) > 0 {
			refs := slices.Clone(sv.ArtifactRefs)
			slices.Sort(refs)
			pairs := make([][2]string, len(refs))
			for i, id := range refs {
				pairs[i] = [2]string{id, artifacts[id]}
			}
			d.ArtifactsDigest = digest(pairs)
		}
		if defs := scripts[sv.Name]; len(defs) > 0 {
			slices.Sort(defs)
			d.ScriptsDigest = digest(defs)
		}
		if len(sv.Checks) > 0 {
			d.ChecksDigest = digest(sv.Checks)
			if sv.DeployMode == "dual" {
				targetChecks := func(kind string) string {
					var checks []CheckSpec
					for _, c := range sv.Checks {
						if c.AppliesTo(kind) {
							c.TargetKind = ""
							checks = append(checks, c)
						}
					}
					if len(checks) == 0 {
						return ""
					}
					return digest(checks)
				}
				d.hostChecks, d.containerChecks = targetChecks("host"), targetChecks("container")
			}
		}
		if len(sv.DefaultSpec) > 0 {
			d.DefaultSpecDigest = digest(sv.DefaultSpec)
		}
		d.Combined = digest(d)
		out[sv.Name] = d
	}
	return out
}

func shortDigest(d string) string {
	d = strings.TrimSpace(d)
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// registerArtifacts registers a version's scripts and packages atomically.
func (s *Service) registerArtifacts(ctx context.Context, envID, versionID string, actor registrationActor, comment string) ([]RegisteredArtifact, error) {
	comment, err := registrationComment(comment)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, envID); err != nil {
		return nil, err
	}
	if err := actor.lock(ctx, tx, envID, perm.PermOpsSoftwareWrite); err != nil {
		return nil, err
	}
	pv, err := readRegistrationVersion(ctx, tx, versionID, true)
	if err != nil {
		return nil, err
	}

	registered, err := registerArtifactsTx(ctx, tx, pv, envID, actor.id)
	if err != nil {
		return nil, err
	}
	event := actor.event(envID, "product_version.register_artifacts", versionID, map[string]any{
		"product": pv.Product, "version": pv.Version, "count": len(registered), "comment": comment,
	})
	if err := audit.RecordEnv(ctx, tx, event); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return registered, nil
}

// Use the same environment lock as software uploads. Select one source
// per package, reuse existing IDs, and return a receipt for every source.
// A missing RETURNING row leaves a NULL id and aborts the transaction.
func registerArtifactsTx(ctx context.Context, tx *sql.Tx, pv ProductVersion, envID, actorID string) ([]RegisteredArtifact, error) {
	return store.Rows(ctx, tx, func(rows *sql.Rows, item *RegisteredArtifact) error {
		return rows.Scan(&item.ArtifactID, &item.SourceID, &item.Name, &item.Version, &item.SHA256, &item.SizeBytes, &item.Reused)
	}, `WITH files AS (
   SELECT artifact_id,service_name,coalesce(nullif(service_name,''),nullif(name,''),artifact_id) AS name,
     coalesce(nullif(artifact_version,''),$2) AS version,lower(sha256) AS digest,
     regexp_replace(rel_path,'^.*/','') AS filename,size_bytes,storage_location
   FROM delivery_version_artifacts
   WHERE version_id=$1 AND artifact_type IN ('package','release')
 ), chosen AS (
   SELECT DISTINCT ON (f.name,f.version,f.digest) f.*, a.id AS existing
   FROM files f LEFT JOIN software_artifacts a ON a.environment_id=$3
     AND a.name=f.name AND a.version=f.version AND a.digest=f.digest
   ORDER BY f.name,f.version,f.digest,f.service_name,f.artifact_id,a.artifact_type,a.id
 ), created AS (
   INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,created_by)
   SELECT replace(gen_random_uuid()::text,'-',''),$3,'kitting',name,version,filename,digest,size_bytes,'local',storage_location,$4
   FROM chosen WHERE existing IS NULL
   RETURNING id,name,version,digest
 )
 SELECT coalesce(c.existing,i.id),f.artifact_id,f.name,f.version,f.digest,f.size_bytes,
        c.existing IS NOT NULL OR f.artifact_id<>c.artifact_id
 FROM files f JOIN chosen c USING(name,version,digest)
 LEFT JOIN created i USING(name,version,digest)
 ORDER BY f.service_name,f.artifact_id`, pv.ID, pv.Version, envID, actorID)
}

func (a registrationActor) event(envID, action, versionID string, detail map[string]any) audit.Event {
	return audit.Event{
		ProjectID: envID, ActorID: a.id, ActorName: a.name, ActorType: cmp.Or(a.kind, "user"),
		Action: action, ResourceType: "product_version", ResourceID: versionID, Detail: detail,
	}
}

// 仅改变新工程可选范围。重复停用保留第一次的时间和操作人。
func (s *Service) setVersionDisabled(ctx context.Context, versionID string, disabled bool, actorName string) (ProductVersionListItem, error) {
	update := `UPDATE delivery_product_versions
 SET disabled_at=CASE WHEN $2 THEN coalesce(disabled_at,now()) END,
     disabled_by=CASE WHEN NOT $2 THEN '' WHEN disabled_at IS NULL THEN $3 ELSE disabled_by END
 WHERE id=$1 RETURNING ` + versionFields
	items, err := queryVersions(ctx, s.DB, update, []any{versionID, disabled, actorName}, "", false)
	if err != nil {
		return ProductVersionListItem{}, err
	}
	if len(items) == 0 {
		return ProductVersionListItem{}, sql.ErrNoRows
	}
	return items[0], nil
}
