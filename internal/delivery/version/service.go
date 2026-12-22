package version

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/kitting"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const maxVersionFileBytes = 8 << 20 // 8 MiB cap per SQL / rollback SQL / container manifest file (B16)

const noManifestFile = "交付齐套源目录（delivery.kit_root）里没有这个文件"

var versionFileLabels = map[string]string{"sql": " SQL 文件", "sql_rollback": "回退 SQL 文件", "container_manifest": "容器清单"}

// Options configures the Product Version service (P5-16).
type Options struct {
	DB                *sql.DB
	KitRoot           string // Platform delivery.kit_root (HIOPS_DELIVERY_KIT_ROOT)
	ArtifactStoreRoot string // Platform transferred artifact storage directory (defaults to SoftwarePackageRoot)
	DefaultPublicKey  ed25519.PublicKey
	RequireSignature  bool
	Routes            *httpx.RouteRegistry

	AccountAdmin func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ActorAuth    func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ProjectAuth  func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB    func(ctx context.Context, envID string) (*sql.DB, string, error)

	// OnBeforeCopyArtifact is an optional test hook invoked before copying each artifact in ImportManifestV2 (B16).
	OnBeforeCopyArtifact func(index int, a ArtifactEntry) error
	// OnVersionImported is an optional hook invoked after a Manifest v2 product version finishes importing (P5-20 #4).
	OnVersionImported func(ctx context.Context, pv ProductVersion, actorID string) error
	// OnVersionEnvSync is an optional idempotent recovery hook invoked when syncing a ready version into one environment.
	OnVersionEnvSync func(ctx context.Context, envID string, pv ProductVersion, actorID string) error
	// StaleImportingTTL applies only to reservations without a known owner (default 1h).
	StaleImportingTTL time.Duration
}

// Service manages immutable Product Versions (platform-scoped Manifest v2 & env-local v1),
// streaming artifact verification/transfer, version diffing, unified software_artifacts
// registration, and automatic environment script registration (Z5).
type Service struct {
	DB                *sql.DB
	KitRoot           string
	ArtifactStoreRoot string
	DefaultPublicKey  ed25519.PublicKey
	RequireSignature  bool
	Routes            *httpx.RouteRegistry

	AccountAdmin func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ActorAuth    func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ProjectAuth  func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB    func(ctx context.Context, envID string) (*sql.DB, string, error)

	// OnBeforeCopyArtifact is an optional test hook invoked before copying each artifact in ImportManifestV2 (B16).
	OnBeforeCopyArtifact func(index int, a ArtifactEntry) error
	// OnVersionImported is an optional hook invoked after a Manifest v2 product version finishes importing (P5-20 #4).
	OnVersionImported func(ctx context.Context, pv ProductVersion, actorID string) error
	// OnVersionEnvSync is an optional idempotent recovery hook invoked when syncing a ready version into one environment.
	OnVersionEnvSync func(ctx context.Context, envID string, pv ProductVersion, actorID string) error
	// StaleImportingTTL applies only to reservations without a known owner (default 1h).
	StaleImportingTTL time.Duration
}

// NewService constructs a Product Version Service.
func NewService(opts Options) *Service {
	return &Service{
		DB:                   opts.DB,
		KitRoot:              opts.KitRoot,
		ArtifactStoreRoot:    opts.ArtifactStoreRoot,
		DefaultPublicKey:     opts.DefaultPublicKey,
		RequireSignature:     opts.RequireSignature,
		Routes:               opts.Routes,
		AccountAdmin:         opts.AccountAdmin,
		ActorAuth:            opts.ActorAuth,
		ProjectAuth:          opts.ProjectAuth,
		OpenEnvDB:            opts.OpenEnvDB,
		OnBeforeCopyArtifact: opts.OnBeforeCopyArtifact,
		OnVersionImported:    opts.OnVersionImported,
		OnVersionEnvSync:     opts.OnVersionEnvSync,
		StaleImportingTTL:    opts.StaleImportingTTL,
	}
}

func (s *Service) staleImportingTTL() time.Duration {
	if s != nil && s.StaleImportingTTL > 0 {
		return s.StaleImportingTTL
	}
	return time.Hour
}

func cleanManifestRelPath(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "请填写产品版本清单相对路径"
	}
	rel := strings.TrimPrefix(filepath.ToSlash(trimmed), "/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\x00\\") {
		return "", "清单相对路径无效，不能包含上级目录或非法字符"
	}
	return rel, ""
}

func validateImportPlatformRequest(req ImportRequest) (string, ed25519.PublicKey, bool, httpx.FieldErrors) {
	var fe httpx.FieldErrors
	rel, pathMsg := cleanManifestRelPath(req.ManifestRelPath)
	if pathMsg != "" {
		fe.Add("manifestRelPath", pathMsg)
	}
	var pubKey ed25519.PublicKey
	hasPubKey := false
	if rawKey := strings.TrimSpace(req.PublicKeyBase64); rawKey != "" {
		decoded, decErr := base64.StdEncoding.DecodeString(rawKey)
		if decErr != nil || len(decoded) != ed25519.PublicKeySize {
			fe.Add("publicKeyBase64", "签名公钥不是有效的 Ed25519 公钥")
		} else {
			pubKey = ed25519.PublicKey(decoded)
			hasPubKey = true
		}
	}
	return rel, pubKey, hasPubKey, fe
}

func validateImportEnvV1Request(req ImportV1Request) (string, httpx.FieldErrors) {
	var fe httpx.FieldErrors
	rel, pathMsg := cleanManifestRelPath(req.ManifestRelPath)
	if pathMsg != "" {
		fe.Add("manifestRelPath", pathMsg)
	}
	return rel, fe
}

// ImportManifestV2 imports an immutable platform-level Product Version from KitRoot:
//  1. Validates Manifest v2 structure, service DAG, mandatory SHA-256, optional Ed25519 signature;
//  2. Loads & validates scripts and templates (checking every template ${VAR} is declared);
//  3. Stream-verifies and copies EVERY artifact O(1) RAM with configurable size cap (1-byte tamper rejected!);
//  4. Persists immutable delivery_product_versions + child tables (never fails for unapproved scripts!).
func (s *Service) ImportManifestV2(ctx context.Context, req ImportRequest, actorID, actorName, actorType string) (ProductVersion, error) {
	if strings.TrimSpace(s.KitRoot) == "" {
		return ProductVersion{}, httpx.Rejection("平台尚未配置交付齐套源目录（delivery.kit_root）")
	}
	storeBase := strings.TrimSpace(s.ArtifactStoreRoot)
	if storeBase == "" {
		return ProductVersion{}, httpx.Rejection("未配置版本制品库目录（software.package_root）")
	}
	relManifest, parsedKey, hasParsedKey, fe := validateImportPlatformRequest(req)
	if fe.Any() {
		return ProductVersion{}, fe.Err()
	}

	kitRoot, err := os.OpenRoot(s.KitRoot)
	if err != nil {
		return ProductVersion{}, unreadableFile("交付齐套源目录（delivery.kit_root）", err)
	}
	defer kitRoot.Close()

	rawManifest, err := kitRoot.ReadFile(filepath.FromSlash(relManifest))
	if errors.Is(err, fs.ErrNotExist) {
		fe.Add("manifestRelPath", noManifestFile)
		return ProductVersion{}, fe.Err()
	}
	if err != nil {
		return ProductVersion{}, unreadableFile("清单文件 "+relManifest+" ", err)
	}

	pubKey := s.DefaultPublicKey
	if hasParsedKey {
		pubKey = parsedKey
	}
	requireSig := s.RequireSignature || req.RequireSignature
	manifest, manifestDigest, signedVerified, err := ParseAndValidateManifestV2(rawManifest, pubKey, requireSig)
	if err != nil {
		return ProductVersion{}, err
	}

	// Open product directory strictly confined inside KitRoot.
	prodRelDir := filepath.ToSlash(filepath.Dir(relManifest))
	prodFullDir := filepath.Join(s.KitRoot, filepath.FromSlash(prodRelDir))
	prodRoot, err := os.OpenRoot(prodFullDir)
	if err != nil {
		return ProductVersion{}, unreadableFile("产品版本目录 "+prodRelDir+" ", err)
	}
	defer prodRoot.Close()

	// Pre-validate scripts and service files (SQL, rollback SQL, container manifest <= 8 MiB)
	// BEFORE reserving DB row or touching disk (B16 #4).
	for i := range manifest.Scripts {
		sc := &manifest.Scripts[i]
		rel := strings.TrimPrefix(filepath.ToSlash(sc.Path), "/")
		data, rerr := prodRoot.ReadFile(filepath.FromSlash(rel))
		if rerr != nil {
			return ProductVersion{}, unreadableFile("脚本 "+sc.Name+" 的文件 "+rel+" ", rerr)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if gotSHA != sc.SHA256 {
			return ProductVersion{}, httpx.Rejectf("脚本 %s SHA-256 校验失败（期望 %s，实际 %s）", sc.Name, sc.SHA256, gotSHA)
		}
		sc.Content = string(data)
	}

	readVersionFile := func(svcName, kind, relPath string) (VersionFile, error) {
		what := fmt.Sprintf("服务 %s 的%s %s ", svcName, versionFileLabels[kind], relPath)
		rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
		if rel == "" || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\x00\\") {
			return VersionFile{}, httpx.Rejectf("%s路径无效", what)
		}
		info, serr := prodRoot.Stat(filepath.FromSlash(rel))
		if serr != nil {
			return VersionFile{}, unreadableFile(what, serr)
		}
		if info.IsDir() {
			return VersionFile{}, httpx.Rejectf("%s是目录，不是文件", what)
		}
		if info.Size() > maxVersionFileBytes {
			return VersionFile{}, httpx.Rejectf("%s超过 8 MiB 上限", what)
		}
		data, rerr := prodRoot.ReadFile(filepath.FromSlash(rel))
		if rerr != nil {
			return VersionFile{}, unreadableFile(what, rerr)
		}
		sum := sha256.Sum256(data)
		return VersionFile{
			ID:          store.UID(),
			ServiceName: svcName,
			Kind:        kind,
			RelPath:     relPath,
			SHA256:      hex.EncodeToString(sum[:]),
			SizeBytes:   len(data),
			Content:     string(data),
		}, nil
	}
	var versionFiles []VersionFile
	for _, svc := range manifest.Services {
		if strings.TrimSpace(svc.SQLFile) != "" {
			vf, ferr := readVersionFile(svc.Name, "sql", svc.SQLFile)
			if ferr != nil {
				return ProductVersion{}, ferr
			}
			versionFiles = append(versionFiles, vf)
		}
		if strings.TrimSpace(svc.SQLRollbackFile) != "" {
			vf, ferr := readVersionFile(svc.Name, "sql_rollback", svc.SQLRollbackFile)
			if ferr != nil {
				return ProductVersion{}, ferr
			}
			versionFiles = append(versionFiles, vf)
		}
		if strings.TrimSpace(svc.ContainerManifest) != "" {
			vf, ferr := readVersionFile(svc.Name, "container_manifest", svc.ContainerManifest)
			if ferr != nil {
				return ProductVersion{}, ferr
			}
			versionFiles = append(versionFiles, vf)
		}
	}

	actor := registrationActor{actorID, actorName, actorType}
	targets, err := s.importTargets(ctx, actor, req.ScriptRegistration, len(manifest.Scripts))
	if err != nil {
		return ProductVersion{}, registrationError(err)
	}

	// Both phases and recovery use the same PostgreSQL session and store lock.
	lock, err := s.lockImport(ctx, storeBase, manifest.Product, manifest.Version)
	if errors.Is(err, errImportBusy) {
		return ProductVersion{}, fmt.Errorf("产品版本 %s@%s %w", manifest.Product, manifest.Version, err)
	}
	if err != nil {
		return ProductVersion{}, err
	}
	defer lock.close()
	cleanedStale, err := lock.recoverImport(ctx, "", s.staleImportingTTL())
	if err != nil {
		return ProductVersion{}, err
	}

	// B16 #1: Phase 1 — Reserve unique version row in DB with status='importing' FIRST
	// so duplicate versions fail BEFORE copying any file on disk!
	verID := store.UID()
	upgradeFromJSON, _ := json.Marshal(manifest.UpgradeFrom)
	if len(manifest.UpgradeFrom) == 0 {
		upgradeFromJSON = []byte("[]")
	}
	connectionsJSON, _ := json.Marshal(manifest.Connections)
	if len(manifest.Connections) == 0 {
		connectionsJSON = []byte("[]")
	}
	tx1, err := lock.conn.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx1.Rollback()
	if _, err := tx1.ExecContext(ctx, `INSERT INTO delivery_product_versions(
 id, product, name, version, format_version, scope, env_id, status, description,
 manifest_sha256, manifest_json, upgrade_from, connections, signature, signature_alg, signed_verified, source_dir, created_by
) VALUES($1,$2,$3,$4,2,$5,'','importing',$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		verID, manifest.Product, manifest.Name, manifest.Version, ScopePlatform, manifest.Description,
		manifestDigest, rawManifest, upgradeFromJSON, connectionsJSON, manifest.Signature, manifest.SignatureAlg, signedVerified, prodRelDir, actorID,
	); err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return ProductVersion{}, httpx.Rejection("产品版本已存在（版本不可变，禁止覆盖）")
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

	stagingDir := filepath.Join(storeBase, "versions", ".staging", verID)
	finalDir := filepath.Join(storeBase, "versions", manifest.Product, manifest.Version)
	defer func() {
		if lock.conn != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, e := lock.recoverImport(cleanup, verID, s.staleImportingTTL()); e != nil {
				slog.Warn("版本引入失败，保留现场供启动或重试时恢复", "id", verID, "error", e)
			}
		}
	}()
	if err := lock.stage(verID); err != nil {
		return ProductVersion{}, storeError(err)
	}

	// B16 #1.2: Stream-verify & copy all artifacts into stagingDir (O(1) RAM, rejects 1-byte tamper!).
	maxBytes := kitting.MaxArtifactTransferBytes()
	artByID := make(map[string]ArtifactEntry, len(manifest.Artifactory))
	for i := range manifest.Artifactory {
		a := &manifest.Artifactory[i]
		if s.OnBeforeCopyArtifact != nil {
			if hookErr := s.OnBeforeCopyArtifact(i, *a); hookErr != nil {
				return ProductVersion{}, hookErr
			}
		}
		stagedPath := filepath.Join(stagingDir, a.ID+"-"+filepath.Base(a.Path))
		sz, verr := StreamVerifyAndCopyFile(prodRoot, a.Path, stagedPath, a.ChecksumSHA256, maxBytes)
		if verr != nil {
			return ProductVersion{}, storeError(verr)
		}
		a.Size = sz
		a.StorageLocation = stagedPath
		a.Transferred = true
		artByID[a.ID] = *a
	}

	// B16 #3: Load read-only version templates & validate every ${PARAM} reference.
	// Missing template artifact for deployMode='template' with templateRef fails import (no silent skip!).
	definedParams := make(map[string]bool, len(manifest.Parameters))
	for _, p := range manifest.Parameters {
		definedParams[p.Key] = true
	}
	for i := range manifest.Services {
		svc := &manifest.Services[i]
		if svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" {
			tplArtID := "art-" + svc.TemplateRef
			art, ok := artByID[tplArtID]
			if !ok || art.StorageLocation == "" {
				return ProductVersion{}, httpx.Rejectf("服务 %s 按模板部署但缺少模板制品 %s", svc.Name, tplArtID)
			}
			rawTpl, rerr := os.ReadFile(art.StorageLocation)
			if rerr != nil {
				return ProductVersion{}, fmt.Errorf("读取服务 %s 模板 %s 失败: %w", svc.Name, svc.TemplateRef, rerr)
			}
			if err := validateTemplateParamRefs(svc.Name, rawTpl, definedParams); err != nil {
				return ProductVersion{}, err
			}
			svc.TemplateDoc = rawTpl
		}
	}

	// Begin phase two on the owning session before touching the shared target.
	tx, err := lock.conn.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx.Rollback()
	if err := lock.publish(ctx, tx, verID); err != nil {
		return ProductVersion{}, err
	}
	for i := range manifest.Artifactory {
		a := &manifest.Artifactory[i]
		a.StorageLocation = filepath.Join(finalDir, a.ID+"-"+filepath.Base(a.Path))
	}

	for pos, svc := range manifest.Services {
		depsJSON, _ := json.Marshal(svc.DependsOn)
		if len(svc.DependsOn) == 0 {
			depsJSON = []byte("[]")
		}
		artRefsJSON, _ := json.Marshal(svc.ArtifactRefs)
		if len(svc.ArtifactRefs) == 0 {
			artRefsJSON = []byte("[]")
		}
		specJSON, _ := json.Marshal(svc.DefaultSpec)
		if len(svc.DefaultSpec) == 0 {
			specJSON = []byte("{}")
		}
		polJSON, _ := json.Marshal(svc.FailurePolicy)
		checksJSON, _ := json.Marshal(svc.Checks)
		if len(svc.Checks) == 0 {
			checksJSON = []byte("[]")
		}
		tplDoc := svc.TemplateDoc
		if len(tplDoc) == 0 {
			tplDoc = json.RawMessage("{}")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_services(
 id, version_id, service_name, app, tier, depends_on, deploy_mode, template_ref, template_doc,
 artifact_refs, default_replicas, default_spec, deploy_timeout_seconds, failure_policy, checks,
 connection_name, sql_file, sql_rollback_file, sql_version, container_manifest, position
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)`,
			store.UID(), verID, svc.Name, svc.App, svc.Tier, depsJSON, svc.DeployMode, svc.TemplateRef, tplDoc,
			artRefsJSON, svc.DefaultReplicas, specJSON, svc.DeployTimeoutSeconds, polJSON, checksJSON,
			svc.Connection, svc.SQLFile, svc.SQLRollbackFile, svc.SQLVersion, svc.ContainerManifest, pos,
		); err != nil {
			return ProductVersion{}, err
		}
	}

	for _, p := range manifest.Parameters {
		scope := p.Scope
		if scope != "service" {
			scope = "environment"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_params(
 id, version_id, param_key, scope, service_name, param_type, required, default_value, sensitive, description
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			store.UID(), verID, p.Key, scope, p.Service, p.Type, p.Required, p.DefaultValue, p.Sensitive, p.Description,
		); err != nil {
			return ProductVersion{}, err
		}
	}

	for _, sc := range manifest.Scripts {
		paramsJSON, _ := json.Marshal(sc.Params)
		if len(sc.Params) == 0 {
			paramsJSON = []byte("[]")
		}
		scAction := NormalizeScriptAction(sc.Action)
		if scAction == "" {
			scAction = "install"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_scripts(
 id, version_id, script_name, service_name, action, script_type, script_path, content, sha256, params
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			store.UID(), verID, sc.Name, sc.Service, scAction, sc.Type, sc.Path, sc.Content, sc.SHA256, paramsJSON,
		); err != nil {
			return ProductVersion{}, err
		}
	}

	for _, a := range manifest.Artifactory {
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_artifacts(
 id, version_id, artifact_id, artifact_type, name, service_name, artifact_version, rel_path, pathname, tag_info, sha256, size_bytes, storage_location, transferred
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			store.UID(), verID, a.ID, a.Type, a.Name, a.ServiceName, a.Version, a.Path, a.Pathname, a.TagInfo, a.ChecksumSHA256, a.Size, a.StorageLocation, a.Transferred,
		); err != nil {
			return ProductVersion{}, err
		}
	}

	for _, vf := range versionFiles {
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_files(
 id, version_id, service_name, kind, rel_path, sha256, content
) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			vf.ID, verID, vf.ServiceName, vf.Kind, vf.RelPath, vf.SHA256, vf.Content,
		); err != nil {
			return ProductVersion{}, err
		}
	}

	if err := tx.QueryRowContext(ctx, `UPDATE delivery_product_versions SET status='ready'
WHERE id=$1 AND status='importing' RETURNING id`, verID).Scan(&verID); err != nil {
		return ProductVersion{}, err
	}
	// Z5 is part of phase two. An uncommitted version and its directories
	// are recovered by the same B16 owner if any registration fails.
	imported, err := loadVersion(ctx, tx, verID)
	if err != nil {
		return ProductVersion{}, err
	}
	for _, target := range targets {
		if err := target.register(ctx, tx, imported, actor, true); err != nil {
			return ProductVersion{}, registrationError(err)
		}
	}
	if err := lock.verifyOwner(verID); err != nil {
		return ProductVersion{}, err
	}
	if err := lock.verifyDirectory(filepath.Join(manifest.Product, manifest.Version), verID); err != nil {
		return ProductVersion{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProductVersion{}, err
	}
	// A completed directory is never eligible for crash recovery, even if a
	// stale database snapshot is restored against the same store.
	if err := lock.root.Remove(filepath.Join(manifest.Product, manifest.Version, lock.marker(verID))); err != nil {
		slog.Warn("版本已引入，移除暂存标记失败", "id", verID, "error", err)
	}
	lock.close() // Return the connection before audit, hooks or reads from the pool.
	s.recordPlatformAudit(ctx, actorID, actorName, actorType, "product_version.import", verID, map[string]any{
		"product":        manifest.Product,
		"version":        manifest.Version,
		"manifestSha256": manifestDigest,
		"signedVerified": signedVerified,
		"services":       len(manifest.Services),
		"artifacts":      len(manifest.Artifactory),
		"scripts":        len(manifest.Scripts),
	})
	if cleanedStale {
		imported.Notice = "上次引入未完成，已清理"
	}
	if len(imported.Scripts) > 0 && len(targets) == 0 {
		imported.Notice = strings.TrimSpace(imported.Notice + " 版本已引入，未找到可用的环境脚本库，脚本未登记")
	}
	if s.OnVersionImported != nil {
		if hookErr := s.OnVersionImported(ctx, imported, actorID); hookErr != nil {
			slog.Warn("产品版本已引入，但后续模板或清单同步未全部完成", "id", verID, "product", imported.Product, "version", imported.Version, "error", hookErr)
			s.recordPlatformAudit(ctx, actorID, actorName, actorType, "product_version.post_import_sync_failed", verID, map[string]any{
				"product": imported.Product,
				"version": imported.Version,
				"stage":   "post_import_sync",
			})
			imported.Notice = strings.TrimSpace(imported.Notice + " 版本已引入，但部分环境自带模板或清单同步失败，请稍后在目标环境重试同步或重启服务恢复")
		}
	}
	return imported, nil
}

// ImportEnvLocalV1 imports a Manifest v1 (package.json) combined with an environment's
// existing delivery_services catalog as a read-only "env_local" ProductVersion (方案 5.8 / P5-16).
func (s *Service) ImportEnvLocalV1(ctx context.Context, envID string, req ImportV1Request, actorID, actorName, actorType string) (ProductVersion, error) {
	if strings.TrimSpace(s.KitRoot) == "" {
		return ProductVersion{}, httpx.Rejection("平台尚未配置交付齐套源目录（delivery.kit_root）")
	}
	rel, fe := validateImportEnvV1Request(req)
	if fe.Any() {
		return ProductVersion{}, fe.Err()
	}
	kitRoot, err := os.OpenRoot(s.KitRoot)
	if err != nil {
		return ProductVersion{}, unreadableFile("交付齐套源目录（delivery.kit_root）", err)
	}
	defer kitRoot.Close()
	raw, err := kitRoot.ReadFile(filepath.FromSlash(rel))
	if errors.Is(err, fs.ErrNotExist) {
		fe.Add("manifestRelPath", noManifestFile)
		return ProductVersion{}, fe.Err()
	}
	if err != nil {
		return ProductVersion{}, unreadableFile("清单文件 "+rel+" ", err)
	}
	var v1 struct {
		ID          string          `json:"id"`
		Name        string          `json:"name"`
		Version     string          `json:"version"`
		Description string          `json:"description"`
		Artifactory []ArtifactEntry `json:"artifactory"`
	}
	if err := json.Unmarshal(raw, &v1); err != nil || strings.TrimSpace(v1.Version) == "" || len(v1.Artifactory) == 0 {
		return ProductVersion{}, httpx.Rejection("不支持的清单格式（v1 清单缺少 version 或 artifactory）")
	}
	product := strings.TrimSpace(req.Product)
	if product == "" {
		product = strings.TrimSpace(v1.Name)
	}
	if product == "" {
		product = "env-local-" + envID
	}

	// Read existing environment service catalog from delivery_services when available.
	var services []ServiceSpec
	if s.OpenEnvDB != nil {
		if envDB, _, oerr := s.OpenEnvDB(ctx, envID); oerr == nil {
			rows, qerr := envDB.QueryContext(ctx, `SELECT service_name, coalesce(app_id,''), coalesce(service_level,'3'), coalesce(template_match,''), coalesce(deploy_timeout,600)
FROM delivery_services ORDER BY service_level, service_name`)
			if qerr == nil {
				for rows.Next() {
					var name, app, lvl, tpl string
					var timeout int
					if rows.Scan(&name, &app, &lvl, &tpl, &timeout) == nil && name != "" {
						tier := "M3"
						switch strings.TrimSpace(lvl) {
						case "1", "M1":
							tier = "M1"
						case "2", "M2":
							tier = "M2"
						}
						if timeout <= 0 {
							timeout = 600
						}
						services = append(services, ServiceSpec{
							Name:                 name,
							App:                  app,
							Tier:                 tier,
							DeployMode:           "template",
							TemplateRef:          tpl,
							DefaultReplicas:      1,
							DeployTimeoutSeconds: timeout,
						})
					}
				}
				_ = rows.Err()
				rows.Close()
			}
		}
	}
	// Fallback: synthesize services from unique service_name in artifactory if delivery_services is empty.
	if len(services) == 0 {
		seen := map[string]bool{}
		for _, a := range v1.Artifactory {
			sn := strings.TrimSpace(a.ServiceName)
			if sn == "" || seen[sn] {
				continue
			}
			seen[sn] = true
			services = append(services, ServiceSpec{
				Name: sn, App: product, Tier: "M3", DeployMode: "template", DefaultReplicas: 1, DeployTimeoutSeconds: 600,
			})
		}
	}

	sum := sha256.Sum256(raw)
	manifestDigest := hex.EncodeToString(sum[:])

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx.Rollback()

	verID := store.UID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_product_versions(
 id, product, name, version, format_version, scope, env_id, description, manifest_sha256, manifest_json, source_dir, created_by
) VALUES($1,$2,$3,$4,1,$5,$6,$7,$8,$9,$10,$11)`,
		verID, product, v1.Name, v1.Version, ScopeEnvLocal, envID, v1.Description, manifestDigest, raw, filepath.ToSlash(filepath.Dir(rel)), actorID,
	); err != nil {
		if pqErr, ok := errors.AsType[*pq.Error](err); ok && pqErr.Code == "23505" {
			return ProductVersion{}, httpx.Rejectf("环境本地版本 %s@%s 已存在", product, v1.Version)
		}
		return ProductVersion{}, err
	}
	for pos, svc := range services {
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_services(
 id, version_id, service_name, app, tier, deploy_mode, template_ref, default_replicas, deploy_timeout_seconds, position
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			store.UID(), verID, svc.Name, svc.App, svc.Tier, svc.DeployMode, svc.TemplateRef, svc.DefaultReplicas, svc.DeployTimeoutSeconds, pos,
		); err != nil {
			return ProductVersion{}, err
		}
	}
	for idx, a := range v1.Artifactory {
		aid := strings.TrimSpace(a.ID)
		if aid == "" {
			aid = fmt.Sprintf("v1-art-%d", idx+1)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_artifacts(
 id, version_id, artifact_id, artifact_type, name, service_name, artifact_version, rel_path, pathname, tag_info, sha256, size_bytes, transferred
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,false)`,
			store.UID(), verID, aid, a.Type, a.Name, a.ServiceName, a.Version, a.Path, a.Pathname, a.TagInfo, strings.ToLower(a.ChecksumSHA256), a.Size,
		); err != nil {
			return ProductVersion{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ProductVersion{}, err
	}
	_ = recordEnvAudit(ctx, s.DB, envID, actorID, actorName, actorType, "product_version.import_v1", verID, map[string]any{
		"product": product,
		"version": v1.Version,
		"scope":   ScopeEnvLocal,
	})
	imported, err := s.GetVersion(ctx, verID)
	if err != nil {
		return ProductVersion{}, err
	}
	if s.OnVersionImported != nil {
		if hookErr := s.OnVersionImported(ctx, imported, actorID); hookErr != nil {
			slog.Warn("环境本地版本已引入，但后续模板或清单同步未全部完成", "id", verID, "envId", envID, "product", imported.Product, "version", imported.Version, "error", hookErr)
			_ = recordEnvAudit(ctx, s.DB, envID, actorID, actorName, actorType, "product_version.post_import_sync_failed", verID, map[string]any{
				"product": imported.Product,
				"version": imported.Version,
				"scope":   ScopeEnvLocal,
				"stage":   "post_import_sync",
			})
			imported.Notice = strings.TrimSpace(imported.Notice + " 版本已引入，但当前环境自带模板或清单同步失败，请稍后重试同步或重启服务恢复")
		}
	}
	return imported, nil
}

// GetVersion loads an immutable version for internal import and execution
// callers. User-facing lookups must bind the reader via readVersions first.
func (s *Service) GetVersion(ctx context.Context, versionID string) (ProductVersion, error) {
	if !validVersionID(versionID) {
		return ProductVersion{}, sql.ErrNoRows
	}
	return loadVersion(ctx, s.DB, versionID)
}

type versionQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadVersion(ctx context.Context, db versionQueryer, versionID string) (ProductVersion, error) {
	var pv ProductVersion
	var upRaw, connRaw []byte
	err := db.QueryRowContext(ctx, `SELECT
 id, product, name, version, format_version, scope, env_id, description,
 manifest_sha256, upgrade_from, coalesce(connections,'[]'::jsonb), signed_verified, signature_alg, source_dir, created_by, created_at,
 disabled_at, disabled_by
FROM delivery_product_versions WHERE id=$1`, versionID).Scan(
		&pv.ID, &pv.Product, &pv.Name, &pv.Version, &pv.FormatVersion, &pv.Scope, &pv.EnvID, &pv.Description,
		&pv.ManifestSHA256, &upRaw, &connRaw, &pv.SignedVerified, &pv.SignatureAlg, &pv.SourceDir, &pv.CreatedBy, &pv.CreatedAt,
		&pv.DisabledAt, &pv.DisabledBy,
	)
	if err != nil {
		return ProductVersion{}, err
	}
	_ = json.Unmarshal(upRaw, &pv.UpgradeFrom)
	_ = json.Unmarshal(connRaw, &pv.Connections)

	sRows, err := db.QueryContext(ctx, `SELECT
 service_name, app, tier, depends_on, deploy_mode, template_ref, template_doc,
 artifact_refs, default_replicas, default_spec, deploy_timeout_seconds, failure_policy, checks,
 coalesce(connection_name,''), sql_file, sql_rollback_file, sql_version, container_manifest
FROM delivery_version_services WHERE version_id=$1 ORDER BY position ASC, service_name ASC`, versionID)
	if err != nil {
		return ProductVersion{}, err
	}
	for sRows.Next() {
		var sv ServiceSpec
		var depsRaw, tplRaw, artRaw, specRaw, polRaw, chkRaw []byte
		if err := sRows.Scan(&sv.Name, &sv.App, &sv.Tier, &depsRaw, &sv.DeployMode, &sv.TemplateRef, &tplRaw,
			&artRaw, &sv.DefaultReplicas, &specRaw, &sv.DeployTimeoutSeconds, &polRaw, &chkRaw,
			&sv.Connection, &sv.SQLFile, &sv.SQLRollbackFile, &sv.SQLVersion, &sv.ContainerManifest); err != nil {
			sRows.Close()
			return ProductVersion{}, err
		}
		_ = json.Unmarshal(depsRaw, &sv.DependsOn)
		sv.TemplateDoc = tplRaw
		_ = json.Unmarshal(artRaw, &sv.ArtifactRefs)
		_ = json.Unmarshal(specRaw, &sv.DefaultSpec)
		_ = json.Unmarshal(polRaw, &sv.FailurePolicy)
		_ = json.Unmarshal(chkRaw, &sv.Checks)
		pv.Services = append(pv.Services, sv)
	}
	if err := sRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	if err := sRows.Err(); err != nil {
		return ProductVersion{}, err
	}

	pRows, err := db.QueryContext(ctx, `SELECT param_key, scope, service_name, param_type, required, default_value, sensitive, description
FROM delivery_version_params WHERE version_id=$1 ORDER BY scope, service_name, param_key`, versionID)
	if err != nil {
		return ProductVersion{}, err
	}
	for pRows.Next() {
		var p ParamDefinition
		if err := pRows.Scan(&p.Key, &p.Scope, &p.Service, &p.Type, &p.Required, &p.DefaultValue, &p.Sensitive, &p.Description); err != nil {
			pRows.Close()
			return ProductVersion{}, err
		}
		pv.Parameters = append(pv.Parameters, p)
	}
	if err := pRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	if err := pRows.Err(); err != nil {
		return ProductVersion{}, err
	}

	scRows, err := db.QueryContext(ctx, `SELECT script_name, service_name, coalesce(action,'install'), script_type, script_path, content, sha256, coalesce(params,'[]'::jsonb)
FROM delivery_version_scripts WHERE version_id=$1 ORDER BY service_name, script_name`, versionID)
	if err != nil {
		return ProductVersion{}, err
	}
	for scRows.Next() {
		var sc ScriptEntry
		var paramsRaw []byte
		if err := scRows.Scan(&sc.Name, &sc.Service, &sc.Action, &sc.Type, &sc.Path, &sc.Content, &sc.SHA256, &paramsRaw); err != nil {
			scRows.Close()
			return ProductVersion{}, err
		}
		if err := json.Unmarshal(paramsRaw, &sc.Params); err != nil {
			scRows.Close()
			return ProductVersion{}, err
		}
		pv.Scripts = append(pv.Scripts, sc)
	}
	if err := scRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	if err := scRows.Err(); err != nil {
		return ProductVersion{}, err
	}

	aRows, err := db.QueryContext(ctx, `SELECT artifact_id, artifact_type, name, service_name, artifact_version, rel_path, pathname, tag_info, sha256, size_bytes, storage_location, transferred
FROM delivery_version_artifacts WHERE version_id=$1 ORDER BY service_name, artifact_id`, versionID)
	if err != nil {
		return ProductVersion{}, err
	}
	for aRows.Next() {
		var a ArtifactEntry
		if err := aRows.Scan(&a.ID, &a.Type, &a.Name, &a.ServiceName, &a.Version, &a.Path, &a.Pathname, &a.TagInfo, &a.ChecksumSHA256, &a.Size, &a.StorageLocation, &a.Transferred); err != nil {
			aRows.Close()
			return ProductVersion{}, err
		}
		pv.Artifacts = append(pv.Artifacts, a)
	}
	if err := aRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	if err := aRows.Err(); err != nil {
		return ProductVersion{}, err
	}

	fRows, err := db.QueryContext(ctx, `SELECT id, version_id, service_name, kind, rel_path, sha256, octet_length(content)
FROM delivery_version_files WHERE version_id=$1 ORDER BY service_name, kind`, versionID)
	if err != nil {
		return ProductVersion{}, err
	}
	for fRows.Next() {
		var vf VersionFile
		if err := fRows.Scan(&vf.ID, &vf.VersionID, &vf.ServiceName, &vf.Kind, &vf.RelPath, &vf.SHA256, &vf.SizeBytes); err != nil {
			fRows.Close()
			return ProductVersion{}, err
		}
		pv.Files = append(pv.Files, vf)
	}
	if err := fRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	return pv, fRows.Err()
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
	sum := sha256.Sum256([]byte(content))
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, strings.TrimSpace(digest)) {
		return "", "", "", fmt.Errorf("版本库文件 %s（%s）摘要校验失败（期望 %s，实际 %s）", relPath, kind, digest, got)
	}
	return relPath, content, got, nil
}

// ListVersions returns product versions visible at platform level (envID=="") or to a specific environment.
func (s *Service) ListVersions(ctx context.Context, envID, product string, limit int) ([]ProductVersionListItem, error) {
	return queryVersions(ctx, s.DB, envID, product, limit, false, false)
}

// Recheck inventory and execution visibility in the same snapshot as the
// page. Callers without a principal get the original metadata projection.
func (s *Service) listEnvVersions(ctx context.Context, actorID, envID, product string, limit int) ([]ProductVersionListItem, error) {
	if actorID == "" || envID == "" {
		return s.ListVersions(ctx, envID, product, limit)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	allowed := func(permission string) (bool, error) {
		decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
			SubjectID: actorID, ScopeType: perm.ScopeEnvironment, EnvID: envID, Permission: permission,
		})
		return decision.Allowed, err
	}
	inventory, err := allowed(perm.PermDeliveryProjectRead)
	if err != nil {
		return nil, err
	}
	runs, err := allowed(perm.PermOpsRecordRead)
	if err != nil {
		return nil, err
	}
	return queryVersions(ctx, tx, envID, product, limit, inventory, inventory && runs)
}

func queryVersions(ctx context.Context, db versionQueryer, envID, product string, limit int, inventory, runs bool) ([]ProductVersionListItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	product = strings.TrimSpace(product)
	filter := platformVersionFilter + ` AND ($1='' OR product=$1) ORDER BY created_at DESC, id DESC LIMIT $2`
	args := []any{product, limit}
	if envID != "" {
		filter = environmentVersionFilter + ` AND ($2='' OR product=$2) ORDER BY created_at DESC, id DESC LIMIT $3`
		args = []any{envID, product, limit}
	}
	// Limit visible versions first. Count the same service rows as loadVersion
	// in this statement's snapshot, without fetching service definitions.
	query := `WITH page AS (
 SELECT id,product,name,version,format_version,scope,env_id,description,
        manifest_sha256,upgrade_from,signed_verified,signature_alg,created_by,created_at,disabled_at
 FROM delivery_product_versions WHERE ` + filter + `
 ), counts AS (
 SELECT s.version_id, count(*) AS service_count
 FROM delivery_version_services s JOIN page p ON p.id=s.version_id
 GROUP BY s.version_id
 )`
	// No join to a restricted source when the corresponding permission is
	// absent. The platform query has no dependency on environment tables.
	columns, joins := "NULL::bigint, NULL::boolean", ""
	if inventory {
		query += `, live AS (
 SELECT p.id, count(DISTINCT l.service_name) AS deployed
 FROM page p JOIN delivery_live_inventory l
   ON l.env_id=$1 AND l.product=p.product AND l.version_id=p.id AND l.version=p.version
 JOIN delivery_version_services s ON s.version_id=p.id AND s.service_name=l.service_name
 WHERE l.source_status IN ('verified','reconciled') AND l.running_replicas>0
   AND btrim(l.target_key)<>'' AND btrim(l.service_name)<>''
 GROUP BY p.id
 )`
		columns = "live.deployed, NULL::boolean"
		joins = " LEFT JOIN live ON live.id=p.id"
	}
	if runs {
		// Use each item's actual destination, including mixed-version
		// rollbacks. A draft, verify run or manual removal is not a deploy.
		query += `, active AS (
 SELECT DISTINCT p.id
 FROM page p JOIN delivery_v2_plan_items i ON i.env_id=$1 AND i.to_version_id=p.id AND i.to_version=p.version
 JOIN delivery_version_services s ON s.version_id=p.id AND s.service_name=i.service_name
 JOIN delivery_v2_projects j ON j.id=i.project_id AND j.env_id=i.env_id AND j.product=p.product
 JOIN exec_runs r ON r.id=j.execution_run_id AND r.id=i.execution_id AND r.env_id=j.env_id AND r.source_ref=j.id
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
	rows, err := db.QueryContext(ctx, query+`
 SELECT p.*, coalesce(c.service_count,0), `+columns+`
 FROM page p LEFT JOIN counts c ON c.version_id=p.id`+joins+`
 ORDER BY p.created_at DESC, p.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProductVersionListItem
	for rows.Next() {
		var pv ProductVersionListItem
		var deployed sql.NullInt64
		var deploying sql.NullBool
		var upRaw []byte
		if err := rows.Scan(&pv.ID, &pv.Product, &pv.Name, &pv.Version, &pv.FormatVersion, &pv.Scope, &pv.EnvID, &pv.Description,
			&pv.ManifestSHA256, &upRaw, &pv.SignedVerified, &pv.SignatureAlg, &pv.CreatedBy, &pv.CreatedAt, &pv.DisabledAt, &pv.ServiceCount, &deployed, &deploying); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(upRaw, &pv.UpgradeFrom)
		if deployed.Int64 > 0 || deploying.Bool {
			pv.Deployment = &VersionDeployment{DeployedServiceCount: deployed.Int64, Deploying: deploying.Bool}
		}
		out = append(out, pv)
	}
	return out, rows.Err()
}

// ComputeServiceComponentDigests computes content-based SHA-256 component digests for every
// service in pv (scripts per action, SQL content, rollback SQL content, container manifest content,
// artifacts, checks, default spec, deploy mode, and template) so both DiffVersions and
// patch-upgrade planning detect any real content change even when file paths & versions stay identical (B14).
func ComputeServiceComponentDigests(pv ProductVersion) map[string]ServiceComponentDigests {
	artByID := make(map[string]ArtifactEntry, len(pv.Artifacts))
	for _, a := range pv.Artifacts {
		artByID[a.ID] = a
	}
	fileByKey := make(map[string]VersionFile, len(pv.Files))
	for _, vf := range pv.Files {
		fileByKey[vf.ServiceName+"|"+vf.Kind] = vf
	}
	scriptsBySvc := make(map[string][]string)
	for _, sc := range pv.Scripts {
		act := NormalizeScriptAction(sc.Action)
		if act == "" {
			act = "install"
		}
		scriptsBySvc[sc.Service] = append(scriptsBySvc[sc.Service], act+":"+sc.Name+":"+strings.ToLower(strings.TrimSpace(sc.SHA256)))
	}
	hashStr := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}

	out := make(map[string]ServiceComponentDigests, len(pv.Services))
	for _, sv := range pv.Services {
		d := ServiceComponentDigests{
			DeployMode: strings.TrimSpace(sv.DeployMode),
		}
		// Template digest (templateRef + templateDoc)
		tplDoc := strings.TrimSpace(string(sv.TemplateDoc))
		if tplDoc == "{}" || tplDoc == "null" {
			tplDoc = ""
		}
		if strings.TrimSpace(sv.TemplateRef) != "" || tplDoc != "" {
			d.TemplateDigest = hashStr(strings.TrimSpace(sv.TemplateRef) + "|" + tplDoc)
		}
		// SQL content digest (from delivery_version_files; fallback only when file row absent)
		if vf, ok := fileByKey[sv.Name+"|sql"]; ok && strings.TrimSpace(vf.SHA256) != "" {
			d.SQLDigest = strings.ToLower(strings.TrimSpace(vf.SHA256))
		} else if strings.TrimSpace(sv.SQLFile) != "" || strings.TrimSpace(sv.SQLVersion) != "" {
			d.SQLDigest = hashStr(strings.TrimSpace(sv.SQLFile) + "|" + strings.TrimSpace(sv.SQLVersion))
		}
		// SQL rollback content digest
		if vf, ok := fileByKey[sv.Name+"|sql_rollback"]; ok && strings.TrimSpace(vf.SHA256) != "" {
			d.SQLRollbackDigest = strings.ToLower(strings.TrimSpace(vf.SHA256))
		} else if strings.TrimSpace(sv.SQLRollbackFile) != "" {
			d.SQLRollbackDigest = hashStr(strings.TrimSpace(sv.SQLRollbackFile))
		}
		// Container manifest content digest
		if vf, ok := fileByKey[sv.Name+"|container_manifest"]; ok && strings.TrimSpace(vf.SHA256) != "" {
			d.ContainerManifestDigest = strings.ToLower(strings.TrimSpace(vf.SHA256))
		} else if cm := strings.TrimSpace(sv.ContainerManifest); cm != "" {
			d.ContainerManifestDigest = hashStr(cm)
		}
		// Artifacts digest
		if len(sv.ArtifactRefs) > 0 {
			refs := append([]string(nil), sv.ArtifactRefs...)
			sort.Strings(refs)
			var b strings.Builder
			for _, ref := range refs {
				a := artByID[ref]
				b.WriteString(ref)
				b.WriteByte(':')
				b.WriteString(strings.ToLower(strings.TrimSpace(a.ChecksumSHA256)))
				b.WriteByte('\n')
			}
			d.ArtifactsDigest = hashStr(b.String())
		}
		// Scripts digest (per action)
		if scs := scriptsBySvc[sv.Name]; len(scs) > 0 {
			cp := append([]string(nil), scs...)
			sort.Strings(cp)
			d.ScriptsDigest = hashStr(strings.Join(cp, "\n"))
		}
		// Checks digest
		if len(sv.Checks) > 0 {
			if raw, err := json.Marshal(sv.Checks); err == nil {
				d.ChecksDigest = hashStr(string(raw))
			}
		}
		// DefaultSpec digest
		if len(sv.DefaultSpec) > 0 {
			keys := make([]string, 0, len(sv.DefaultSpec))
			for k := range sv.DefaultSpec {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b strings.Builder
			for _, k := range keys {
				b.WriteString(k)
				b.WriteByte('=')
				b.WriteString(sv.DefaultSpec[k])
				b.WriteByte('\n')
			}
			d.DefaultSpecDigest = hashStr(b.String())
		}
		// Combined deterministic service digest covering all components
		h := sha256.New()
		for _, part := range []string{
			"mode:" + d.DeployMode,
			"tpl:" + d.TemplateDigest,
			"sql:" + d.SQLDigest,
			"sqlrb:" + d.SQLRollbackDigest,
			"k8s:" + d.ContainerManifestDigest,
			"art:" + d.ArtifactsDigest,
			"script:" + d.ScriptsDigest,
			"checks:" + d.ChecksDigest,
			"spec:" + d.DefaultSpecDigest,
		} {
			_, _ = h.Write([]byte(part + "\n"))
		}
		d.Combined = hex.EncodeToString(h.Sum(nil))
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

// DiffVersions computes structured differences between two ProductVersions across services,
// artifacts, templates, scripts, version files (SQL / container manifest), checks, specs, and parameter definitions (B14).
func (s *Service) DiffVersions(ctx context.Context, fromID, toID string) (VersionDiff, error) {
	from, err := s.GetVersion(ctx, fromID)
	if err != nil {
		return VersionDiff{}, fmt.Errorf("读取源版本失败: %w", err)
	}
	to, err := s.GetVersion(ctx, toID)
	if err != nil {
		return VersionDiff{}, fmt.Errorf("读取目标版本失败: %w", err)
	}
	return CompareVersions(from, to), nil
}

// CompareVersions compares two versions already read in the current environment.
func CompareVersions(from, to ProductVersion) VersionDiff {
	diff := VersionDiff{
		FromVersionID: from.ID,
		FromVersion:   from.Version,
		ToVersionID:   to.ID,
		ToVersion:     to.Version,
	}

	// Artifacts diff
	fromArts := map[string]ArtifactEntry{}
	for _, a := range from.Artifacts {
		fromArts[a.ID] = a
	}
	toArts := map[string]ArtifactEntry{}
	for _, a := range to.Artifacts {
		toArts[a.ID] = a
		prev, ok := fromArts[a.ID]
		action := "unchanged"
		if !ok {
			action = "added"
		} else if prev.ChecksumSHA256 != a.ChecksumSHA256 {
			action = "changed"
		}
		diff.Artifacts = append(diff.Artifacts, NamedDiffItem{
			Key: a.ID, Service: a.ServiceName, Action: action, FromDigest: prev.ChecksumSHA256, ToDigest: a.ChecksumSHA256,
		})
	}
	for id, prev := range fromArts {
		if _, ok := toArts[id]; !ok {
			diff.Artifacts = append(diff.Artifacts, NamedDiffItem{Key: id, Service: prev.ServiceName, Action: "removed", FromDigest: prev.ChecksumSHA256})
		}
	}

	// Scripts diff
	fromScripts := map[string]ScriptEntry{}
	for _, sc := range from.Scripts {
		fromScripts[sc.Name] = sc
	}
	toScripts := map[string]ScriptEntry{}
	for _, sc := range to.Scripts {
		toScripts[sc.Name] = sc
		prev, ok := fromScripts[sc.Name]
		action := "unchanged"
		if !ok {
			action = "added"
		} else if prev.SHA256 != sc.SHA256 {
			action = "changed"
		}
		diff.Scripts = append(diff.Scripts, NamedDiffItem{
			Key: sc.Name, Service: sc.Service, Action: action, FromDigest: prev.SHA256, ToDigest: sc.SHA256,
		})
	}
	for name, prev := range fromScripts {
		if _, ok := toScripts[name]; !ok {
			diff.Scripts = append(diff.Scripts, NamedDiffItem{Key: name, Service: prev.Service, Action: "removed", FromDigest: prev.SHA256})
		}
	}

	// Parameters diff
	fromParams := map[string]ParamDefinition{}
	for _, p := range from.Parameters {
		fromParams[p.Scope+":"+p.Service+":"+p.Key] = p
	}
	toParams := map[string]ParamDefinition{}
	for _, p := range to.Parameters {
		k := p.Scope + ":" + p.Service + ":" + p.Key
		toParams[k] = p
		prev, ok := fromParams[k]
		action := "unchanged"
		if !ok {
			action = "added"
		} else if prev.Type != p.Type || prev.Required != p.Required || prev.DefaultValue != p.DefaultValue {
			action = "changed"
		}
		diff.Parameters = append(diff.Parameters, NamedDiffItem{Key: p.Key, Service: p.Service, Action: action, Detail: p.Type})
	}
	for k, prev := range fromParams {
		if _, ok := toParams[k]; !ok {
			diff.Parameters = append(diff.Parameters, NamedDiffItem{Key: prev.Key, Service: prev.Service, Action: "removed", Detail: prev.Type})
		}
	}

	// Services diff using content-based component digests (B14)
	fromDigests := ComputeServiceComponentDigests(from)
	toDigests := ComputeServiceComponentDigests(to)
	fromSvcs := map[string]ServiceSpec{}
	for _, sv := range from.Services {
		fromSvcs[sv.Name] = sv
	}
	toSvcs := map[string]ServiceSpec{}
	for _, sv := range to.Services {
		toSvcs[sv.Name] = sv
		prev, ok := fromSvcs[sv.Name]
		if !ok {
			diff.Services = append(diff.Services, ServiceDiffItem{
				ServiceName:   sv.Name,
				Action:        "added",
				Categories:    []string{"新增服务"},
				ToTemplateRef: sv.TemplateRef,
				Reasons:       []string{"新增服务"},
			})
			continue
		}
		fd := fromDigests[sv.Name]
		td := toDigests[sv.Name]
		var categories []string
		var changes []ServiceFieldDiff
		var reasons []string
		addChange := func(cat, oldD, newD, detail string) {
			categories = append(categories, cat)
			changes = append(changes, ServiceFieldDiff{
				Category:   cat,
				FromDigest: oldD,
				ToDigest:   newD,
				Detail:     detail,
			})
			if detail != "" {
				reasons = append(reasons, fmt.Sprintf("%s（%s）", cat, detail))
			} else if oldD != "" || newD != "" {
				reasons = append(reasons, fmt.Sprintf("%s（%s → %s）", cat, shortDigest(oldD), shortDigest(newD)))
			} else {
				reasons = append(reasons, cat)
			}
		}

		if fd.DeployMode != td.DeployMode {
			addChange("部署方式", fd.DeployMode, td.DeployMode, fmt.Sprintf("%s → %s", fd.DeployMode, td.DeployMode))
		}
		if fd.TemplateDigest != td.TemplateDigest {
			addChange("模板", fd.TemplateDigest, td.TemplateDigest, "")
		}
		if fd.SQLDigest != td.SQLDigest || prev.SQLVersion != sv.SQLVersion {
			detail := ""
			if prev.SQLVersion != sv.SQLVersion {
				detail = fmt.Sprintf("版本 %s → %s", prev.SQLVersion, sv.SQLVersion)
			}
			addChange("SQL 内容", fd.SQLDigest, td.SQLDigest, detail)
		}
		if fd.SQLRollbackDigest != td.SQLRollbackDigest {
			addChange("SQL 回退脚本", fd.SQLRollbackDigest, td.SQLRollbackDigest, "")
		}
		if fd.ContainerManifestDigest != td.ContainerManifestDigest {
			addChange("容器清单", fd.ContainerManifestDigest, td.ContainerManifestDigest, "")
		}
		if fd.ArtifactsDigest != td.ArtifactsDigest {
			var changedRefs []string
			seenRef := map[string]bool{}
			for _, ref := range sv.ArtifactRefs {
				seenRef[ref] = true
				if fromArts[ref].ChecksumSHA256 != toArts[ref].ChecksumSHA256 {
					changedRefs = append(changedRefs, ref)
				}
			}
			for _, ref := range prev.ArtifactRefs {
				if !seenRef[ref] {
					changedRefs = append(changedRefs, "-"+ref)
				}
			}
			sort.Strings(changedRefs)
			addChange("制品", fd.ArtifactsDigest, td.ArtifactsDigest, strings.Join(changedRefs, ", "))
		}
		if fd.ScriptsDigest != td.ScriptsDigest {
			var changedSc []string
			for _, sc := range to.Scripts {
				if sc.Service == sv.Name && fromScripts[sc.Name].SHA256 != sc.SHA256 {
					changedSc = append(changedSc, sc.Name)
				}
			}
			for _, sc := range from.Scripts {
				if sc.Service == sv.Name {
					if _, exists := toScripts[sc.Name]; !exists {
						changedSc = append(changedSc, "-"+sc.Name)
					}
				}
			}
			sort.Strings(changedSc)
			addChange("脚本", fd.ScriptsDigest, td.ScriptsDigest, strings.Join(changedSc, ", "))
		}
		if fd.ChecksDigest != td.ChecksDigest {
			addChange("检查项", fd.ChecksDigest, td.ChecksDigest, "")
		}
		if fd.DefaultSpecDigest != td.DefaultSpecDigest {
			addChange("默认规格", fd.DefaultSpecDigest, td.DefaultSpecDigest, "")
		}

		action := "unchanged"
		if len(changes) > 0 {
			action = "changed"
		}
		diff.Services = append(diff.Services, ServiceDiffItem{
			ServiceName:     sv.Name,
			Action:          action,
			Categories:      categories,
			Changes:         changes,
			Reasons:         reasons,
			FromTemplateRef: prev.TemplateRef,
			ToTemplateRef:   sv.TemplateRef,
		})
	}
	for name, prev := range fromSvcs {
		if _, ok := toSvcs[name]; !ok {
			diff.Services = append(diff.Services, ServiceDiffItem{
				ServiceName:     name,
				Action:          "removed",
				Categories:      []string{"移除服务"},
				Reasons:         []string{"移除服务"},
				FromTemplateRef: prev.TemplateRef,
			})
		}
	}
	sort.Slice(diff.Services, func(i, j int) bool { return diff.Services[i].ServiceName < diff.Services[j].ServiceName })
	return diff
}

// RegisterArtifactsIntoEnv registers transferred package/release artifacts from versionID into
// envID's unified software_artifacts table (storage_kind='local') so POST /environments/{env}/releases
// can deploy them directly to real Go Agents with O(1) RAM streaming (问题 28c / P5-16).
func (s *Service) RegisterArtifactsIntoEnv(ctx context.Context, envID, versionID, actorID, actorName, actorType string) ([]map[string]any, error) {
	actor := registrationActor{actorID, actorName, actorType}
	target, err := s.registrationTarget(ctx, envID, actor, RegisterVersionScriptsRequest{})
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pv, err := target.visibleVersion(ctx, tx, versionID)
	if err != nil {
		return nil, err
	}
	if err := target.register(ctx, tx, pv, actor, false); err != nil {
		return nil, err
	}
	if err := actor.allow(ctx, tx, envID, perm.PermOpsSoftwareWrite); err != nil {
		return nil, err
	}

	var registered []map[string]any
	err = store.WithEnvironmentTables(ctx, tx, target.namespace, func() error {
		var err error
		registered, err = registerArtifactsTx(ctx, tx, pv, envID, target.app, actorID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := recordEnvAudit(ctx, tx, envID, actorID, actorName, actorType, "product_version.register_artifacts", versionID, map[string]any{
		"product": pv.Product, "version": pv.Version, "count": len(registered),
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return registered, nil
}

func registerArtifactsTx(ctx context.Context, tx *sql.Tx, pv ProductVersion, envID, appID, actorID string) ([]map[string]any, error) {
	var registered []map[string]any
	for _, a := range pv.Artifacts {
		if a.Type != "package" && a.Type != "release" {
			continue
		}
		if a.StorageLocation == "" {
			continue
		}
		artID := store.UID()
		name := a.ServiceName
		if name == "" {
			name = a.Name
		}
		ver := a.Version
		if ver == "" {
			ver = pv.Version
		}
		// Check if already registered for this (project_id, name, version, digest).
		var existingID string
		if tx.QueryRowContext(ctx, `SELECT id FROM software_artifacts WHERE project_id=$1 AND name=$2 AND version=$3 AND lower(digest)=$4 LIMIT 1`,
			envID, name, ver, strings.ToLower(a.ChecksumSHA256)).Scan(&existingID) == nil && existingID != "" {
			registered = append(registered, map[string]any{
				"artifactId": existingID,
				"sourceId":   a.ID,
				"name":       name,
				"version":    ver,
				"sha256":     a.ChecksumSHA256,
				"sizeBytes":  a.Size,
				"reused":     true,
			})
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, created_by, updated_by
) VALUES($1,$2,$3,'kitting',$4,$5,$6,$7,$8,'local',$9,'ProductVersion',$10,$11)`,
			artID, envID, appID, name, ver, filepath.Base(a.Path), strings.ToLower(a.ChecksumSHA256), a.Size, a.StorageLocation, actorID, actorID,
		); err != nil {
			return nil, err
		}
		registered = append(registered, map[string]any{
			"artifactId": artID,
			"sourceId":   a.ID,
			"name":       name,
			"version":    ver,
			"sha256":     a.ChecksumSHA256,
			"sizeBytes":  a.Size,
			"reused":     false,
		})
	}
	return registered, nil
}

func truncatePreview(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func (s *Service) recordPlatformAudit(ctx context.Context, actorID, actorName, actorType, action, resID string, detail map[string]any) {
	if s.DB == nil {
		return
	}
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		if actorType == store.SubjectTypePersonalToken {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
		actorType = "user"
	}
	_ = auditpkg.RecordPlatform(ctx, s.DB, auditpkg.Event{
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "product_version",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}

func recordEnvAudit(ctx context.Context, db auditpkg.DBExec, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) error {
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		if actorType == store.SubjectTypePersonalToken {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
		actorType = "user"
	}
	return auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "product_version",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}

// SetVersionDisabled takes a version out of the picker for new delivery
// projects, or puts it back. Projects that already use it are not touched.
func (s *Service) SetVersionDisabled(ctx context.Context, versionID string, disabled bool, actorName string) (ProductVersionListItem, error) {
	var item ProductVersionListItem
	var res sql.Result
	var err error
	if disabled {
		res, err = s.DB.ExecContext(ctx, `UPDATE delivery_product_versions
 SET disabled_at=coalesce(disabled_at, now()), disabled_by=CASE WHEN disabled_at IS NULL THEN $2 ELSE disabled_by END
 WHERE id=$1`, versionID, actorName)
	} else {
		res, err = s.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET disabled_at=NULL, disabled_by='' WHERE id=$1`, versionID)
	}
	if err != nil {
		return item, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return item, sql.ErrNoRows
	}
	err = s.DB.QueryRowContext(ctx, `SELECT id, product, name, version, disabled_at FROM delivery_product_versions WHERE id=$1`, versionID).
		Scan(&item.ID, &item.Product, &item.Name, &item.Version, &item.DisabledAt)
	return item, err
}
