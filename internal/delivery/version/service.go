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
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/kitting"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const maxVersionFileBytes = 8 << 20 // 8 MiB cap per SQL / rollback SQL / container manifest file (B16)

// Options configures the Product Version service (P5-16).
type Options struct {
	DB                *sql.DB
	KitRoot           string // Platform delivery.kit_root (HIOPS_DELIVERY_KIT_ROOT)
	ArtifactStoreRoot string // Platform transferred artifact storage directory (defaults to SoftwarePackageRoot)
	DefaultPublicKey  ed25519.PublicKey
	RequireSignature  bool
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	AccountAdmin      func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ActorAuth         func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB         func(ctx context.Context, envID string) (*sql.DB, string, error)

	// OnBeforeCopyArtifact is an optional test hook invoked before copying each artifact in ImportManifestV2 (B16).
	OnBeforeCopyArtifact func(index int, a ArtifactEntry) error
	// OnVersionImported is an optional hook invoked after a Manifest v2 product version finishes importing (P5-20 #4).
	OnVersionImported func(ctx context.Context, pv ProductVersion, actorID string) error
	// StaleImportingTTL controls when an interrupted status='importing' record is eligible for automatic cleanup (default 1h, B16).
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
	LegacyAPIV1Prefix string
	AccountAdmin      func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ActorAuth         func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB         func(ctx context.Context, envID string) (*sql.DB, string, error)

	// OnBeforeCopyArtifact is an optional test hook invoked before copying each artifact in ImportManifestV2 (B16).
	OnBeforeCopyArtifact func(index int, a ArtifactEntry) error
	// OnVersionImported is an optional hook invoked after a Manifest v2 product version finishes importing (P5-20 #4).
	OnVersionImported func(ctx context.Context, pv ProductVersion, actorID string) error
	// StaleImportingTTL controls when an interrupted status='importing' record is eligible for automatic cleanup (default 1h, B16).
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
		LegacyAPIV1Prefix:    opts.LegacyAPIV1Prefix,
		AccountAdmin:         opts.AccountAdmin,
		ActorAuth:            opts.ActorAuth,
		ProjectAuth:          opts.ProjectAuth,
		OpenEnvDB:            opts.OpenEnvDB,
		OnBeforeCopyArtifact: opts.OnBeforeCopyArtifact,
		OnVersionImported:    opts.OnVersionImported,
		StaleImportingTTL:    opts.StaleImportingTTL,
	}
}

func (s *Service) staleImportingTTL() time.Duration {
	if s != nil && s.StaleImportingTTL > 0 {
		return s.StaleImportingTTL
	}
	return time.Hour
}

// CleanupStaleImports removes interrupted status='importing' rows older than StaleImportingTTL
// (default 1 hour) along with their staging and target directories (B16).
func (s *Service) CleanupStaleImports(ctx context.Context) (int, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	cutoff := time.Now().Add(-s.staleImportingTTL())
	rows, err := s.DB.QueryContext(ctx, `SELECT id, product, version
FROM delivery_product_versions
WHERE status='importing' AND created_at < $1
ORDER BY created_at ASC`, cutoff)
	if err != nil {
		return 0, err
	}
	type staleRow struct{ id, product, version string }
	var stale []staleRow
	for rows.Next() {
		var r staleRow
		if serr := rows.Scan(&r.id, &r.product, &r.version); serr != nil {
			rows.Close()
			return 0, serr
		}
		stale = append(stale, r)
	}
	if rerr := rows.Err(); rerr != nil {
		rows.Close()
		return 0, rerr
	}
	rows.Close()

	storeBase := strings.TrimSpace(s.ArtifactStoreRoot)
	cleaned := 0
	for _, r := range stale {
		if storeBase != "" {
			_ = os.RemoveAll(filepath.Join(storeBase, "versions", ".staging", r.id))
			_ = os.RemoveAll(filepath.Join(storeBase, "versions", r.product, r.version))
		}
		res, derr := s.DB.ExecContext(ctx, `DELETE FROM delivery_product_versions WHERE id=$1 AND status='importing'`, r.id)
		if derr != nil {
			return cleaned, derr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			cleaned++
		}
	}
	return cleaned, nil
}

func (s *Service) cleanupStaleImportForVersion(ctx context.Context, storeBase, product, ver string) (bool, error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	var existingID string
	var createdAt time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT id, created_at
FROM delivery_product_versions
WHERE scope=$1 AND env_id='' AND product=$2 AND version=$3 AND status='importing'
LIMIT 1`, ScopePlatform, product, ver).Scan(&existingID, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if time.Since(createdAt) < s.staleImportingTTL() {
		return false, fmt.Errorf("产品版本 %s@%s 正在引入中，请勿重复提交", product, ver)
	}
	if storeBase != "" {
		_ = os.RemoveAll(filepath.Join(storeBase, "versions", ".staging", existingID))
		_ = os.RemoveAll(filepath.Join(storeBase, "versions", product, ver))
	}
	if _, derr := s.DB.ExecContext(ctx, `DELETE FROM delivery_product_versions WHERE id=$1 AND status='importing'`, existingID); derr != nil {
		return false, derr
	}
	return true, nil
}

// ImportManifestV2 imports an immutable platform-level Product Version from KitRoot:
//  1. Validates Manifest v2 structure, service DAG, mandatory SHA-256, optional Ed25519 signature;
//  2. Loads & validates scripts and templates (checking every template ${VAR} is declared);
//  3. Stream-verifies and copies EVERY artifact O(1) RAM with configurable size cap (1-byte tamper rejected!);
//  4. Persists immutable delivery_product_versions + child tables (never fails for unapproved scripts!).
func (s *Service) ImportManifestV2(ctx context.Context, req ImportRequest, actorID, actorName, actorType string) (ProductVersion, error) {
	if strings.TrimSpace(s.KitRoot) == "" {
		return ProductVersion{}, errors.New("平台尚未配置交付齐套源目录（delivery.kit_root）")
	}
	storeBase := strings.TrimSpace(s.ArtifactStoreRoot)
	if storeBase == "" {
		return ProductVersion{}, errors.New("未配置版本制品库目录（software.package_root）")
	}
	relManifest := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(req.ManifestRelPath)), "/")
	if relManifest == "" || strings.Contains(relManifest, "..") || strings.ContainsAny(relManifest, "\x00\\") {
		return ProductVersion{}, errors.New("manifestRelPath 路径无效")
	}

	kitRoot, err := os.OpenRoot(s.KitRoot)
	if err != nil {
		return ProductVersion{}, fmt.Errorf("无法打开交付源目录: %w", err)
	}
	defer kitRoot.Close()

	rawManifest, err := kitRoot.ReadFile(filepath.FromSlash(relManifest))
	if err != nil {
		return ProductVersion{}, fmt.Errorf("读取清单文件 %s 失败: %w", relManifest, err)
	}

	pubKey := s.DefaultPublicKey
	if strings.TrimSpace(req.PublicKeyBase64) != "" {
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(req.PublicKeyBase64))
		if decErr != nil || len(decoded) != ed25519.PublicKeySize {
			return ProductVersion{}, errors.New("publicKeyBase64 不是有效的 Ed25519 公钥")
		}
		pubKey = ed25519.PublicKey(decoded)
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
		return ProductVersion{}, fmt.Errorf("无法打开产品版本目录: %w", err)
	}
	defer prodRoot.Close()

	// Pre-validate scripts and service files (SQL, rollback SQL, container manifest <= 8 MiB)
	// BEFORE reserving DB row or touching disk (B16 #4).
	for i := range manifest.Scripts {
		sc := &manifest.Scripts[i]
		rel := strings.TrimPrefix(filepath.ToSlash(sc.Path), "/")
		data, rerr := prodRoot.ReadFile(filepath.FromSlash(rel))
		if rerr != nil {
			return ProductVersion{}, fmt.Errorf("读取版本脚本 %s 失败: %w", sc.Name, rerr)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if gotSHA != sc.SHA256 {
			return ProductVersion{}, fmt.Errorf("脚本 %s SHA-256 校验失败（期望 %s，实际 %s）", sc.Name, sc.SHA256, gotSHA)
		}
		sc.Content = string(data)
	}

	readVersionFile := func(svcName, kind, relPath string) (VersionFile, error) {
		rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
		if rel == "" || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\x00\\") {
			return VersionFile{}, fmt.Errorf("服务 %s 的 %s 文件路径无效: %q", svcName, kind, relPath)
		}
		info, serr := prodRoot.Stat(filepath.FromSlash(rel))
		if serr != nil {
			return VersionFile{}, fmt.Errorf("读取服务 %s 的 %s 文件 %s 失败: %w", svcName, kind, relPath, serr)
		}
		if info.IsDir() {
			return VersionFile{}, fmt.Errorf("服务 %s 的 %s 路径 %s 是目录而非文件", svcName, kind, relPath)
		}
		if info.Size() > maxVersionFileBytes {
			return VersionFile{}, fmt.Errorf("服务 %s 的 %s 文件 %s 超过 8 MiB 上限", svcName, kind, relPath)
		}
		data, rerr := prodRoot.ReadFile(filepath.FromSlash(rel))
		if rerr != nil {
			return VersionFile{}, fmt.Errorf("读取服务 %s 的 %s 文件 %s 失败: %w", svcName, kind, relPath, rerr)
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
		if strings.TrimSpace(svc.ContainerManifest) != "" && !strings.Contains(svc.ContainerManifest, "\n") && !strings.Contains(svc.ContainerManifest, "apiVersion:") {
			vf, ferr := readVersionFile(svc.Name, "container_manifest", svc.ContainerManifest)
			if ferr != nil {
				return ProductVersion{}, ferr
			}
			versionFiles = append(versionFiles, vf)
		}
	}

	// B16 audit: Clean up any stale (>1h) interrupted status='importing' row and its leftover
	// staging/target directories for this (product, version) before reserving the new import.
	cleanedStale, cerr := s.cleanupStaleImportForVersion(ctx, storeBase, manifest.Product, manifest.Version)
	if cerr != nil {
		return ProductVersion{}, cerr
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
	tx1, err := s.DB.BeginTx(ctx, nil)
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
			return ProductVersion{}, fmt.Errorf("产品版本 %s@%s 已存在（版本不可变，禁止覆盖）", manifest.Product, manifest.Version)
		}
		return ProductVersion{}, err
	}
	if err := tx1.Commit(); err != nil {
		return ProductVersion{}, err
	}

	stagingDir := filepath.Join(storeBase, "versions", ".staging", verID)
	finalDir := filepath.Join(storeBase, "versions", manifest.Product, manifest.Version)
	renamedFinal := false
	committedReady := false
	defer func() {
		if !committedReady {
			_ = os.RemoveAll(stagingDir)
			if renamedFinal {
				_ = os.RemoveAll(finalDir)
			}
			_, _ = s.DB.ExecContext(context.Background(), `DELETE FROM delivery_product_versions WHERE id=$1 AND status='importing'`, verID)
		}
	}()

	// B16 #1.5: Refuse if target directory already exists on disk (e.g. leftover from a crash).
	if _, serr := os.Stat(finalDir); serr == nil {
		return ProductVersion{}, fmt.Errorf("版本目标目录已存在，请管理员检查后处理，禁止覆盖：%s", finalDir)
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
			return ProductVersion{}, verr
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
				return ProductVersion{}, fmt.Errorf("服务 %s 按模板部署但缺少模板制品 %s", svc.Name, tplArtID)
			}
			rawTpl, rerr := os.ReadFile(art.StorageLocation)
			if rerr != nil {
				return ProductVersion{}, fmt.Errorf("读取服务 %s 模板 %s 失败: %w", svc.Name, svc.TemplateRef, rerr)
			}
			if err := ValidateTemplateParamRefs(rawTpl, definedParams); err != nil {
				return ProductVersion{}, fmt.Errorf("服务 %s %w", svc.Name, err)
			}
			svc.TemplateDoc = rawTpl
		}
	}

	// B16 #1.3: Atomically rename stagingDir -> finalDir on the same filesystem!
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o755); err != nil {
		return ProductVersion{}, fmt.Errorf("创建版本库目录失败: %w", err)
	}
	if _, serr := os.Stat(finalDir); serr == nil {
		return ProductVersion{}, fmt.Errorf("版本目标目录已存在，请管理员检查后处理，禁止覆盖：%s", finalDir)
	}
	if _, serr := os.Stat(stagingDir); os.IsNotExist(serr) {
		if err := os.MkdirAll(stagingDir, 0o755); err != nil {
			return ProductVersion{}, fmt.Errorf("创建版本暂存目录失败: %w", err)
		}
	}
	if err := os.Rename(stagingDir, finalDir); err != nil {
		return ProductVersion{}, fmt.Errorf("原子提交版本目录失败: %w", err)
	}
	renamedFinal = true
	for i := range manifest.Artifactory {
		a := &manifest.Artifactory[i]
		a.StorageLocation = filepath.Join(finalDir, a.ID+"-"+filepath.Base(a.Path))
	}

	// Phase 2 DB tx: insert child tables + delivery_version_files and flip status -> 'ready'.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ProductVersion{}, err
	}
	defer tx.Rollback()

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

	if _, err := tx.ExecContext(ctx, `UPDATE delivery_product_versions SET status='ready' WHERE id=$1`, verID); err != nil {
		return ProductVersion{}, err
	}

	if err := tx.Commit(); err != nil {
		return ProductVersion{}, err
	}
	committedReady = true
	s.recordPlatformAudit(ctx, actorID, actorName, actorType, "product_version.import", verID, map[string]any{
		"product":        manifest.Product,
		"version":        manifest.Version,
		"manifestSha256": manifestDigest,
		"signedVerified": signedVerified,
		"services":       len(manifest.Services),
		"artifacts":      len(manifest.Artifactory),
		"scripts":        len(manifest.Scripts),
	})
	// Z5: automatically register version scripts into existing environments so Agents sync without any approval step.
	if s.OpenEnvDB != nil && len(manifest.Scripts) > 0 {
		if envRows, qerr := s.DB.QueryContext(ctx, `SELECT id FROM env_environments ORDER BY id`); qerr == nil {
			var envIDs []string
			for envRows.Next() {
				var eid string
				if envRows.Scan(&eid) == nil && strings.TrimSpace(eid) != "" {
					envIDs = append(envIDs, eid)
				}
			}
			_ = envRows.Err()
			envRows.Close()
			for _, eid := range envIDs {
				_, _ = s.RegisterVersionScriptsForEnv(ctx, eid, verID, RegisterVersionScriptsRequest{}, actorID, actorName, actorType)
			}
		}
	}
	imported, err := s.GetVersion(ctx, verID)
	if err != nil {
		return ProductVersion{}, err
	}
	if cleanedStale {
		imported.Notice = "上次引入未完成，已清理"
	}
	if s.OnVersionImported != nil {
		_ = s.OnVersionImported(ctx, imported, actorID)
	}
	return imported, nil
}

// ImportEnvLocalV1 imports a Manifest v1 (package.json) combined with an environment's
// existing delivery_services catalog as a read-only "env_local" ProductVersion (方案 5.8 / P5-16).
func (s *Service) ImportEnvLocalV1(ctx context.Context, envID string, req ImportV1Request, actorID, actorName, actorType string) (ProductVersion, error) {
	if strings.TrimSpace(s.KitRoot) == "" {
		return ProductVersion{}, errors.New("平台尚未配置交付齐套源目录（delivery.kit_root）")
	}
	rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(req.ManifestRelPath)), "/")
	if rel == "" || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\x00\\") {
		return ProductVersion{}, errors.New("manifestRelPath 路径无效")
	}
	kitRoot, err := os.OpenRoot(s.KitRoot)
	if err != nil {
		return ProductVersion{}, err
	}
	defer kitRoot.Close()
	raw, err := kitRoot.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return ProductVersion{}, fmt.Errorf("读取 v1 清单失败: %w", err)
	}
	var v1 struct {
		ID          string          `json:"id"`
		Name        string          `json:"name"`
		Version     string          `json:"version"`
		Description string          `json:"description"`
		Artifactory []ArtifactEntry `json:"artifactory"`
	}
	if err := json.Unmarshal(raw, &v1); err != nil || strings.TrimSpace(v1.Version) == "" || len(v1.Artifactory) == 0 {
		return ProductVersion{}, errors.New("不支持的清单格式（v1 清单缺少 version 或 artifactory）")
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
		return ProductVersion{}, fmt.Errorf("环境本地版本 %s@%s 已存在或保存失败: %w", product, v1.Version, err)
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
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "product_version.import_v1", verID, map[string]any{
		"product": product,
		"version": v1.Version,
		"scope":   ScopeEnvLocal,
	})
	imported, err := s.GetVersion(ctx, verID)
	if err != nil {
		return ProductVersion{}, err
	}
	if s.OnVersionImported != nil {
		_ = s.OnVersionImported(ctx, imported, actorID)
	}
	return imported, nil
}

// GetVersion loads a complete ProductVersion including services, parameters, scripts, and artifacts.
func (s *Service) GetVersion(ctx context.Context, versionID string) (ProductVersion, error) {
	var pv ProductVersion
	var upRaw, connRaw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT
 id, product, name, version, format_version, scope, env_id, description,
 manifest_sha256, upgrade_from, coalesce(connections,'[]'::jsonb), signed_verified, signature_alg, source_dir, created_by, created_at
FROM delivery_product_versions WHERE id=$1`, versionID).Scan(
		&pv.ID, &pv.Product, &pv.Name, &pv.Version, &pv.FormatVersion, &pv.Scope, &pv.EnvID, &pv.Description,
		&pv.ManifestSHA256, &upRaw, &connRaw, &pv.SignedVerified, &pv.SignatureAlg, &pv.SourceDir, &pv.CreatedBy, &pv.CreatedAt,
	)
	if err != nil {
		return ProductVersion{}, err
	}
	_ = json.Unmarshal(upRaw, &pv.UpgradeFrom)
	_ = json.Unmarshal(connRaw, &pv.Connections)

	sRows, err := s.DB.QueryContext(ctx, `SELECT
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

	pRows, err := s.DB.QueryContext(ctx, `SELECT param_key, scope, service_name, param_type, required, default_value, sensitive, description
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

	scRows, err := s.DB.QueryContext(ctx, `SELECT script_name, service_name, coalesce(action,'install'), script_type, script_path, content, sha256, coalesce(params,'[]'::jsonb)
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
		_ = json.Unmarshal(paramsRaw, &sc.Params)
		pv.Scripts = append(pv.Scripts, sc)
	}
	if err := scRows.Close(); err != nil {
		return ProductVersion{}, err
	}
	if err := scRows.Err(); err != nil {
		return ProductVersion{}, err
	}

	aRows, err := s.DB.QueryContext(ctx, `SELECT artifact_id, artifact_type, name, service_name, artifact_version, rel_path, pathname, tag_info, sha256, size_bytes, storage_location, transferred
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

	fRows, err := s.DB.QueryContext(ctx, `SELECT id, version_id, service_name, kind, rel_path, sha256, octet_length(content)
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
func (s *Service) ListVersions(ctx context.Context, envID, product string, limit int) ([]ProductVersion, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if envID == "" {
		rows, err = s.DB.QueryContext(ctx, `SELECT id, product, name, version, format_version, scope, env_id, description, manifest_sha256, upgrade_from, signed_verified, signature_alg, created_by, created_at
FROM delivery_product_versions WHERE scope='platform' AND coalesce(status,'ready')='ready' AND ($1='' OR product=$1) ORDER BY created_at DESC, id DESC LIMIT $2`, strings.TrimSpace(product), limit)
	} else {
		rows, err = s.DB.QueryContext(ctx, `SELECT id, product, name, version, format_version, scope, env_id, description, manifest_sha256, upgrade_from, signed_verified, signature_alg, created_by, created_at
FROM delivery_product_versions WHERE (scope='platform' OR env_id=$1) AND coalesce(status,'ready')='ready' AND ($2='' OR product=$2) ORDER BY created_at DESC, id DESC LIMIT $3`, envID, strings.TrimSpace(product), limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProductVersion
	for rows.Next() {
		var pv ProductVersion
		var upRaw []byte
		if err := rows.Scan(&pv.ID, &pv.Product, &pv.Name, &pv.Version, &pv.FormatVersion, &pv.Scope, &pv.EnvID, &pv.Description, &pv.ManifestSHA256, &upRaw, &pv.SignedVerified, &pv.SignatureAlg, &pv.CreatedBy, &pv.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(upRaw, &pv.UpgradeFrom)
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
	return diff, nil
}

// GetVersionScriptsForEnv inspects every script in versionID for envID, checking whether
// each script is already registered in envID's ops_scripts library with matching SHA-256
// and B01 param_rules (Z5: no approval workflow).
func (s *Service) GetVersionScriptsForEnv(ctx context.Context, envID, versionID string) (VersionScriptsView, error) {
	pv, err := s.GetVersion(ctx, versionID)
	if err != nil {
		return VersionScriptsView{}, err
	}
	view := VersionScriptsView{
		VersionID: pv.ID,
		Product:   pv.Product,
		Version:   pv.Version,
		Items:     make([]VersionScriptStatus, 0, len(pv.Scripts)),
	}

	// Inspect already-registered scripts in env's ops_scripts by lower(sha256) (latest revision wins),
	// recording their canonical param_rules so same-SHA scripts with new parameters create a new revision (B01).
	type approvedOpsRow struct {
		id         string
		paramRules map[string]string
	}
	approvedBySHA := map[string]approvedOpsRow{}
	if s.OpenEnvDB != nil {
		if envDB, appID, oerr := s.OpenEnvDB(ctx, envID); oerr == nil {
			rows, qerr := envDB.QueryContext(ctx, `SELECT id, lower(coalesce(sha256,'')), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(coalesce(script_status,''))='approved'
ORDER BY registry_revision DESC, created_date DESC, id DESC`, appID)
			if qerr == nil {
				for rows.Next() {
					var id, dig string
					var rawRules []byte
					if rows.Scan(&id, &dig, &rawRules) == nil && dig != "" {
						if _, already := approvedBySHA[dig]; !already {
							rules := map[string]string{}
							_ = json.Unmarshal(rawRules, &rules)
							approvedBySHA[dig] = approvedOpsRow{id: id, paramRules: rules}
						}
					}
				}
				_ = rows.Err()
				rows.Close()
			}
		}
	}

	// Load prior registration records for this (env, version).
	existing := map[string]struct {
		status, opsID, source string
		reused                bool
	}{}
	aRows, err := s.DB.QueryContext(ctx, `SELECT script_name, status, reused_existing, ops_script_id, approval_source
FROM delivery_version_script_approvals WHERE env_id=$1 AND version_id=$2`, envID, versionID)
	if err == nil {
		for aRows.Next() {
			var name, st, opsID, src string
			var reused bool
			if aRows.Scan(&name, &st, &reused, &opsID, &src) == nil {
				existing[name] = struct {
					status, opsID, source string
					reused                bool
				}{st, opsID, src, reused}
			}
		}
		_ = aRows.Err()
		aRows.Close()
	}

	// Load previous version's script digests (if UpgradeFrom exists) to highlight diffs.
	prevSHA := map[string]string{}
	prevContent := map[string]string{}
	if len(pv.UpgradeFrom) > 0 {
		var prevID string
		if s.DB.QueryRowContext(ctx, `SELECT id FROM delivery_product_versions WHERE product=$1 AND version=$2 AND scope='platform' LIMIT 1`, pv.Product, pv.UpgradeFrom[0]).Scan(&prevID) == nil && prevID != "" {
			if prevVer, perr := s.GetVersion(ctx, prevID); perr == nil {
				for _, sc := range prevVer.Scripts {
					prevSHA[sc.Name] = sc.SHA256
					prevContent[sc.Name] = sc.Content
				}
			}
		}
	}

	allRegistered := true
	for _, sc := range pv.Scripts {
		item := VersionScriptStatus{
			ScriptName:     sc.Name,
			Service:        sc.Service,
			Type:           sc.Type,
			SHA256:         sc.SHA256,
			Status:         "unregistered",
			ContentPreview: truncatePreview(sc.Content, 300),
		}
		if ps, ok := prevSHA[sc.Name]; ok {
			item.PreviousSHA256 = ps
			item.ChangedFromPrev = ps != sc.SHA256
			item.PrevContentSample = truncatePreview(prevContent[sc.Name], 300)
		} else if len(prevSHA) > 0 {
			item.ChangedFromPrev = true
		}

		wantRules := ComputeScriptParamRules(sc, pv.Parameters)
		approvedMatch, hasApproved := approvedBySHA[strings.ToLower(sc.SHA256)]
		sameRules := hasApproved && paramRulesEqual(approvedMatch.paramRules, wantRules)
		if sameRules {
			item.Status = "approved"
			item.ReusedExisting = true
			item.OpsScriptID = approvedMatch.id
			item.ApprovalSource = "reused_sha256"
			view.ApprovedCount++
			view.ReusedCount++
		} else if rec, ok := existing[sc.Name]; ok && rec.status == "approved" && (!hasApproved || sameRules) {
			item.Status = "approved"
			item.ReusedExisting = rec.reused
			item.OpsScriptID = rec.opsID
			item.ApprovalSource = rec.source
			view.ApprovedCount++
			if rec.reused {
				view.ReusedCount++
			}
		} else {
			view.PendingCount++
			allRegistered = false
		}
		view.Items = append(view.Items, item)
	}
	view.AllApproved = allRegistered
	return view, nil
}

// RegisterVersionScriptsForEnv registers every script of versionID into envID's ops_scripts
// library directly as executable ('approved') with SHA-256 digest and B01 param_rules,
// recording audit action 'script.register.from_version' (任务书 Z5 第 3 条).
func (s *Service) RegisterVersionScriptsForEnv(ctx context.Context, envID, versionID string, req RegisterVersionScriptsRequest, actorID, actorName, actorType string) (VersionScriptsView, error) {
	pv, err := s.GetVersion(ctx, versionID)
	if err != nil {
		return VersionScriptsView{}, err
	}
	current, err := s.GetVersionScriptsForEnv(ctx, envID, versionID)
	if err != nil {
		return VersionScriptsView{}, err
	}
	if len(pv.Scripts) == 0 {
		return current, nil
	}
	execUser := strings.TrimSpace(req.ExecuteUser)
	comment := strings.TrimSpace(req.Comment)
	if comment == "" {
		comment = fmt.Sprintf("产品版本自动登记 %s@%s", pv.Product, pv.Version)
	}

	scriptContentByName := map[string]ScriptEntry{}
	for _, sc := range pv.Scripts {
		scriptContentByName[sc.Name] = sc
	}

	var envDB *sql.DB
	var envAppID string
	if s.OpenEnvDB != nil {
		envDB, envAppID, err = s.OpenEnvDB(ctx, envID)
		if err != nil {
			return VersionScriptsView{}, err
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return VersionScriptsView{}, err
	}
	defer tx.Rollback()

	registeredNow := 0
	for _, item := range current.Items {
		sc := scriptContentByName[item.ScriptName]
		reused := item.ReusedExisting
		opsID := item.OpsScriptID
		source := item.ApprovalSource
		if !reused {
			if source == "" {
				source = "version_register:" + pv.Product + "@" + pv.Version
			}
			if envDB != nil {
				wantRules := ComputeScriptParamRules(sc, pv.Parameters)
				opsID, err = upsertApprovedOpsScript(ctx, envDB, envAppID, sc, wantRules, execUser, actorID, source, comment)
				if err != nil {
					return VersionScriptsView{}, err
				}
			}
			registeredNow++
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_script_approvals(
 env_id, version_id, script_name, sha256, status, reused_existing, ops_script_id, approval_source, decided_by, comment, updated_at
) VALUES($1,$2,$3,$4,'approved',$5,$6,$7,$8,$9,now())
ON CONFLICT(env_id, version_id, script_name) DO UPDATE SET
 status='approved', reused_existing=EXCLUDED.reused_existing, ops_script_id=EXCLUDED.ops_script_id,
 approval_source=EXCLUDED.approval_source, decided_by=EXCLUDED.decided_by, comment=EXCLUDED.comment, updated_at=now()`,
			envID, versionID, sc.Name, sc.SHA256, reused, opsID, source, actorID, comment,
		); err != nil {
			return VersionScriptsView{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return VersionScriptsView{}, err
	}
	if registeredNow > 0 {
		s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "script.register.from_version", versionID, map[string]any{
			"product":         pv.Product,
			"version":         pv.Version,
			"registeredCount": registeredNow,
			"reusedCount":     current.ReusedCount,
			"totalScripts":    len(pv.Scripts),
			"comment":         comment,
		})
	}
	return s.GetVersionScriptsForEnv(ctx, envID, versionID)
}

func paramRulesEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func upsertApprovedOpsScript(ctx context.Context, envDB *sql.DB, appID string, sc ScriptEntry, paramRules map[string]string, execUser, actorID, source, comment string) (string, error) {
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	if paramRules == nil {
		paramRules = map[string]string{}
	}

	// Check if exact approved SHA-256 with IDENTICAL param_rules already exists in ops_scripts (B01).
	// If SHA-256 matches but param_rules differ (e.g., new version added a parameter), register a new revision!
	var existingID string
	var existingRulesRaw []byte
	if err := tx.QueryRowContext(ctx, `SELECT id, coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(coalesce(sha256,''))=$2 AND lower(coalesce(script_status,''))='approved'
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`,
		appID, strings.ToLower(sc.SHA256)).Scan(&existingID, &existingRulesRaw); err == nil && existingID != "" {
		existingRules := map[string]string{}
		_ = json.Unmarshal(existingRulesRaw, &existingRules)
		if paramRulesEqual(existingRules, paramRules) {
			return existingID, tx.Commit()
		}
	}

	// Bump ops_script_registry_meta revision atomically so synced Go Agents see the new revision immediately.
	var nextRev int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO ops_script_registry_meta(app_id, revision, updated_at)
 VALUES($1, 2, now())
 ON CONFLICT(app_id) DO UPDATE SET revision = ops_script_registry_meta.revision + 1, updated_at = now()
 RETURNING revision`, appID).Scan(&nextRev); err != nil {
		_ = tx.QueryRowContext(ctx, `SELECT coalesce(max(registry_revision),0)+1 FROM ops_scripts WHERE appid=$1`, appID).Scan(&nextRev)
	}
	if nextRev < 1 {
		nextRev = 1
	}
	var maxRowRev int64
	_ = tx.QueryRowContext(ctx, `SELECT coalesce(max(registry_revision),0) FROM ops_scripts WHERE appid=$1`, appID).Scan(&maxRowRev)
	if nextRev <= maxRowRev {
		nextRev = maxRowRev + 1
		_, _ = tx.ExecContext(ctx, `UPDATE ops_script_registry_meta SET revision=$2, updated_at=now() WHERE app_id=$1`, appID, nextRev)
	}

	rulesJSON, err := json.Marshal(paramRules)
	if err != nil {
		return "", err
	}
	id := store.UID()
	desc := fmt.Sprintf("产品版本脚本 [%s] (%s)", source, sc.Service)
	scriptType := strings.ToLower(strings.TrimSpace(sc.Type))
	if scriptType == "" {
		scriptType = "shell"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_scripts(
 id, appid, script_name, script_desc, type, content, sha256, execute_user, parameters, param_rules, outputs, grade,
 script_status, approved_by, approved_at, approval_comment, registry_revision, created_by, created_date, last_updated_by, last_updated_date
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'[]',$9::jsonb,'[]'::jsonb,'ordinary',$10,$11,now(),$12,$13,$14,now(),$15,now())`,
		id, appID, sc.Name+"-"+id[:6], desc, scriptType, sc.Content, strings.ToLower(sc.SHA256), execUser,
		string(rulesJSON), ops.ScriptStatusApproved, actorID, comment, nextRev, actorID, actorID,
	); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// RegisterArtifactsIntoEnv registers transferred package/release artifacts from versionID into
// envID's unified software_artifacts table (storage_kind='local') so POST /environments/{env}/releases
// can deploy them directly to real Go Agents with O(1) RAM streaming (问题 28c / P5-16).
func (s *Service) RegisterArtifactsIntoEnv(ctx context.Context, envID, versionID, actorID, actorName, actorType string) ([]map[string]any, error) {
	pv, err := s.GetVersion(ctx, versionID)
	if err != nil {
		return nil, err
	}
	if s.OpenEnvDB == nil {
		return nil, errors.New("未配置环境数据库打开器")
	}
	envDB, appID, err := s.OpenEnvDB(ctx, envID)
	if err != nil {
		return nil, err
	}
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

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
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// Z5: automatically register version scripts into this environment's ops_scripts alongside artifacts.
	if len(pv.Scripts) > 0 {
		if _, rerr := s.RegisterVersionScriptsForEnv(ctx, envID, versionID, RegisterVersionScriptsRequest{}, actorID, actorName, actorType); rerr != nil {
			return nil, rerr
		}
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "product_version.register_artifacts", versionID, map[string]any{
		"product": pv.Product,
		"version": pv.Version,
		"count":   len(registered),
	})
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

func (s *Service) recordEnvAudit(ctx context.Context, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) {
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
	_ = auditpkg.RecordEnv(ctx, s.DB, auditpkg.Event{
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
