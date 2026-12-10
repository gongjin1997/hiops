package kitting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/delivery/manifestdigest"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

// The referenced item and status field identify one current operation. A worker
// claim can be recovered after restart; its token prevents a stale completion.
const PackageWorkSchema = artifact.PackageWorkSchema

type service struct {
	wire.Service
}

type packageStores struct {
	source, target      objectstore.ObjectStore
	from, to, targetDir string
	binding             string
}

func storedPackageSources(ctx context.Context, tx *sql.Tx, id string, opts wire.Options, needObjectTarget bool) (packageStores, error) {
	var stores packageStores
	var origin, dest string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(c.`+hiopsstore.LegacyColSourceStore+`,''),coalesce(c.`+hiopsstore.LegacyColTargetStore+`,''),coalesce(c.source_bucket,''),coalesce(c.target_bucket,'')
 FROM `+hiopsstore.LegacyTablePrefix+`package_versions v JOIN ops_project_category_t c ON c.projectcode=v.metadata->>'projectcode' WHERE v.id=$1`, id).Scan(&origin, &dest, &stores.from, &stores.to)
	if err != nil {
		return stores, err
	}
	if stores.from == "" || needObjectTarget && stores.to == "" {
		return stores, wire.RuleArgumentError("请在制品分类中登记本次操作使用的存储桶")
	}
	a, err := artifact.LoadRepository(ctx, tx, opts.CredentialKey, origin)
	if err != nil {
		return stores, err
	}
	artifact.InheritObjectStoreProtocol(&a.Store, opts.Storage)
	stores.source = a.Store
	if needObjectTarget {
		b, err := artifact.LoadRepository(ctx, tx, opts.CredentialKey, dest)
		if err != nil {
			return stores, err
		}
		artifact.InheritObjectStoreProtocol(&b.Store, opts.Storage)
		stores.target = b.Store
		stores.binding = middleStorageBinding(origin, dest, stores)
	}
	return stores, nil
}

func packageDestination(item wire.Object) (key, field string) {
	if wire.Str(item["type"]) == "docker-image" {
		return wire.Str(item["mediumpath"]), "ismidpackexist"
	}
	return wire.Str(item["currpath"]), "iscurrpackexist"
}

func registeredItem(tx *sql.Tx, ctx context.Context, version, id string) (wire.Object, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT metadata FROM "+hiopsstore.LegacyTablePrefix+"package_items WHERE version_id=$1 AND id=$2 FOR UPDATE", version, id).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var out wire.Object
	err = json.Unmarshal(raw, &out)
	return out, err
}

func RegisterPackageWork(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	for _, action := range []string{"check", "copy"} {
		s.FoundationRoute(m, wrap, "POST", "project/"+action, false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
			return foundationPackageWork(tx, r, in, action, opts)
		})
	}
	wire.Mount(m, wrap, wire.RuleModelPrefix+"manage", []wire.Route{
		{Method: "POST", Suffix: "/check", Body: true, Invoke: s.queueSourceCheck},
		{Method: "POST", Suffix: "/recheck", Body: true, Invoke: s.queueSourceCheck},
		{Method: "GET", Suffix: "/service/checkStatus", Body: false, Invoke: s.productPushStatus},
	}, base, opts.Storage)
}

func (s service) productPushStatus(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	version := r.URL.Query().Get("projectId")
	if strings.TrimSpace(version) == "" {
		return wire.Bad("projectId不能为空"), nil
	}
	var total, complete int64
	var failure sql.NullString
	err := tx.QueryRowContext(r.Context(), `SELECT count(*),count(*) FILTER (WHERE metadata->>'iscurrpackexist'='1'),
 (array_agg(coalesce(metadata->>'log','') ORDER BY sequence_no,id) FILTER (WHERE metadata->>'iscurrpackexist'='0'))[1]
 FROM `+hiopsstore.LegacyTablePrefix+`package_items WHERE version_id=$1`, version).Scan(&total, &complete, &failure)
	if err != nil {
		return wire.DBError(), err
	}
	if failure.Valid {
		return wire.Result{Code: "201", Message: failure.String}, nil
	}
	state := "pushing"
	if complete == total {
		state = "complete"
	}
	return wire.Success(wire.Object{"status": state, "total": total, "successCount": complete}), nil
}

func foundationPackageWork(tx *sql.Tx, r *http.Request, in wire.Object, action string, opts wire.Options) (wire.Object, error) {
	ctx := r.Context()
	key := "pathList"
	version := ""
	if action == "copy" {
		key = "data"
		version = wire.Str(in["versionId"])
	}
	list, ok := in[key].([]any)
	if !ok || len(list) == 0 {
		return nil, wire.RuleArgumentError("缺少待处理的制品条目")
	}
	if action == "check" {
		version = wire.Str(wire.AsObject(list[0])["projectid"])
	}
	if version == "" {
		return nil, wire.RuleArgumentError("缺少制品版本编号")
	}
	var locked string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM "+hiopsstore.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", version).Scan(&locked); err != nil {
		return nil, err
	}
	stores, err := storedPackageSources(ctx, tx, version, opts, true)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		input := wire.AsObject(v)
		id := wire.Str(input["id"])
		if id == "" || wire.Str(input["projectid"]) != "" && wire.Str(input["projectid"]) != version {
			return nil, wire.RuleArgumentError("制品条目不属于当前版本")
		}
		row, err := registeredItem(tx, ctx, version, id)
		if err != nil {
			return nil, err
		}
		src := wire.Str(row["origpath"])
		dst, field := packageDestination(row)
		if !wire.ValidTemplatePath(src) || !wire.ValidTemplatePath(dst) {
			return nil, wire.RuleArgumentError("制品目录无效")
		}
		if action == "copy" {
			if err = enqueuePackageWork(ctx, tx, id, field, action, src, dst); err != nil {
				return nil, err
			}
			continue
		}
		sourceOK, err := stores.source.ObjectExists(ctx, stores.from, src)
		if err != nil {
			return nil, err
		}
		targetOK, err := stores.target.ObjectExists(ctx, stores.to, dst)
		if err != nil {
			return nil, err
		}
		// A parallel copy owns the target status until its actual storage receipt.
		_, err = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_items SET metadata=metadata || jsonb_build_object('isorigpackexist',$2::text)
 || CASE WHEN EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`package_work WHERE item=$1 AND field=$3) THEN '{}'::jsonb ELSE jsonb_build_object($3::text,$4::text) END WHERE id=$1`, id, packageExistence(sourceOK), field, packageExistence(targetOK))
		if err != nil {
			return nil, err
		}
	}
	return wire.Object{"count": len(list)}, nil
}

func packageExistence(ok bool) string {
	if ok {
		return "1"
	}
	return "0"
}

func enqueuePackageWork(ctx context.Context, tx *sql.Tx, id, field, kind, src, dst string) error {
	res, e := tx.ExecContext(ctx, `INSERT INTO `+hiopsstore.LegacyTablePrefix+`package_work(item,field,kind,source_path,target_path) VALUES($1,$2,$3,$4,$5) ON CONFLICT(item,field) DO NOTHING`, id, field, kind, src, dst)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	_, e = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_items SET metadata=metadata||jsonb_build_object($2::text,'3') WHERE id=$1`, id, field)
	return e
}

func (s service) queueSourceCheck(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	ctx := r.Context()
	version := wire.Str(in["projectId"])
	if version == "" || wire.Str(in["version"]) == "" {
		return wire.Bad("工程ID和版本号不能为空"), nil
	}
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM "+hiopsstore.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", version).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Bad("没有项目版本信息！"), nil
	}
	if err != nil {
		return wire.DBError(), err
	}
	retry := strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/recheck")
	_, err = tx.ExecContext(ctx, `WITH added AS (INSERT INTO `+hiopsstore.LegacyTablePrefix+`package_work(item,field,kind,source_path)
 SELECT id,'isorigpackexist','check',coalesce(metadata->>'origpath','') FROM `+hiopsstore.LegacyTablePrefix+`package_items WHERE version_id=$1 AND (NOT $2 OR metadata->>'isorigpackexist'='0')
 ON CONFLICT(item,field) DO NOTHING RETURNING item)
 UPDATE `+hiopsstore.LegacyTablePrefix+`package_items i SET metadata=metadata||'{"isorigpackexist":"3"}'::jsonb FROM added WHERE i.id=added.item`, version, retry)
	return wire.Success(nil), err
}

type packageJob struct {
	item, field, kind, src, dst, version, token string
	expectedSHA256                              string
	stores                                      packageStores
	sourceDir                                   string
	imageRegistry                               *oci.ImageRegistry
	restoreImage                                bool
	baseArchives                                []string
	imageArchitecture                           string
	setup                                       error
	sourcePresence                              *string
	middle                                      *middleImageCopy
	sameStore                                   *sameStoreCopy
}

func claimPackageWork(ctx context.Context, db *sql.DB, opts wire.Options) (packageJob, error) {
	var j packageJob
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `WITH next AS (
 SELECT q.item,q.field FROM `+hiopsstore.LegacyTablePrefix+`package_work q JOIN `+hiopsstore.LegacyTablePrefix+`package_items i ON i.id=q.item
 WHERE (q.expires IS NULL OR q.expires<clock_timestamp())
 ORDER BY q.created,q.item FOR UPDATE OF q SKIP LOCKED LIMIT 1)
 UPDATE `+hiopsstore.LegacyTablePrefix+`package_work w SET claim=gen_random_uuid()::text,expires=clock_timestamp()+interval '4 minutes' FROM next,`+hiopsstore.LegacyTablePrefix+`package_items i
 WHERE (w.item,w.field)=(next.item,next.field) AND i.id=w.item RETURNING w.item,w.field,w.kind,w.source_path,w.target_path,i.version_id,w.claim,coalesce(i.metadata->>'checksumSha256','')`).Scan(&j.item, &j.field, &j.kind, &j.src, &j.dst, &j.version, &j.token, &j.expectedSHA256)
	if err != nil {
		return j, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_items SET metadata=metadata||jsonb_build_object($2::text,'2') WHERE id=$1`, j.item, j.field)
	if err != nil {
		return j, err
	}
	if j.kind == "copy" || j.kind == "extract" || j.kind == "image" {
		j.stores, j.sourceDir, j.setup = openKittingMoveStores(ctx, tx, j.version, opts, kittingNeedsObjectTarget(j.kind, j.field))
		if j.kind == "copy" && j.setup == nil {
			j.sameStore, j.setup = loadSameStoreCopy(ctx, tx, j)
		}
		if j.kind == "copy" && j.field == "ismidpackexist" && j.setup == nil && j.sameStore == nil {
			j.middle, j.setup = loadMiddleImageCopy(ctx, tx, j)
		}
		if j.kind == "extract" && j.field == "isorigpackexist" {
			j.stores.target, j.stores.to, j.stores.targetDir = j.stores.source, j.stores.from, j.sourceDir
		}
		if j.kind == "image" && j.setup == nil {
			var category string
			err = tx.QueryRowContext(ctx, `SELECT coalesce(i.metadata->>'packcate',''),coalesce(i.metadata->>'requiresRestore','')='1' OR coalesce(v.metadata->>'operateType','')='revert'
 FROM `+hiopsstore.LegacyTablePrefix+`package_items i JOIN `+hiopsstore.LegacyTablePrefix+`package_versions v ON i.version_id=v.id WHERE i.id=$1`, j.item).Scan(&category, &j.restoreImage)
			if err != nil {
				return j, err
			}
			j.imageArchitecture = kittingImageArchitecture(category)
			j.imageRegistry, j.setup = imageRegistryForVersion(ctx, tx, opts, j.version, j.dst, true)
			if j.setup == nil && j.restoreImage {
				j.baseArchives, j.setup = kittingBaseArchives(ctx, tx, j.version, j.item)
			}
		}
	} else {
		opts = opts.Resolved(ctx)
		j.sourceDir = opts.VersionSourceDir
		j.stores.source = opts.Storage
		j.stores.from = opts.VersionSourceBucket
	}
	return j, tx.Commit()
}

func (j packageJob) execute(ctx context.Context) (bool, string) {
	if j.setup != nil {
		return false, "制品仓库配置无效"
	}
	if !wire.ValidTemplatePath(j.src) {
		return false, "源制品路径无效"
	}
	if j.kind == "image" {
		if ok, msg := j.verifyDeclaredDigest(ctx); !ok {
			return false, msg
		}
		return j.executeKittingImage(ctx)
	}
	if j.kind == "copy" || j.kind == "extract" {
		if !wire.ValidTemplatePath(j.dst) {
			return false, "目标制品路径无效"
		}
		if ok, msg := j.verifyDeclaredDigest(ctx); !ok {
			return false, msg
		}
		if j.kind == "extract" {
			return j.executeKittingZIP(ctx)
		}
		return j.executeVerifiedCopy(ctx)
	}
	if j.sourceDir != "" {
		root, err := os.OpenRoot(j.sourceDir)
		if err != nil {
			return false, "无法读取文件源"
		}
		defer root.Close()
		info, err := root.Stat(filepath.FromSlash(j.src))
		if err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			if j.expectedSHA256 != "" && info.Mode().IsRegular() {
				res := manifestdigest.Verify(root, []manifestdigest.Artifact{{
					Path:   filepath.FromSlash(j.src),
					SHA256: j.expectedSHA256,
				}})
				if !res.OK() {
					return false, res.Problems[0].String()
				}
			}
			return true, "源制品存在"
		}
		return false, "源制品不可用"
	}
	ok, err := j.stores.source.ObjectExists(ctx, j.stores.from, j.src)
	if err != nil {
		return false, "源制品存储未响应"
	}
	if !ok {
		return false, "源制品不存在"
	}
	if j.expectedSHA256 != "" {
		if ok, msg := j.verifyDeclaredDigest(ctx); !ok {
			return false, msg
		}
	}
	return true, "源制品存在"
}

func (j packageJob) verifyDeclaredDigest(ctx context.Context) (bool, string) {
	if strings.TrimSpace(j.expectedSHA256) == "" {
		return true, ""
	}
	if j.sourceDir != "" {
		root, err := os.OpenRoot(j.sourceDir)
		if err != nil {
			return false, "无法读取文件源"
		}
		defer root.Close()
		res := manifestdigest.Verify(root, []manifestdigest.Artifact{{
			Path:   filepath.FromSlash(j.src),
			SHA256: j.expectedSHA256,
		}})
		if !res.OK() {
			return false, res.Problems[0].String()
		}
		return true, ""
	}
	body, _, err := j.stores.source.OpenObject(ctx, j.stores.from, j.src)
	if err != nil {
		return false, "无法读取源制品以校验摘要"
	}
	defer body.Close()
	if err := manifestdigest.VerifyReader(body, j.src, j.expectedSHA256); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// ProcessPackageWork executes one committed item. The receipt and release of
// the lease are atomic. Replaying a copy writes the same source to its bound key.
func ProcessPackageWork(ctx context.Context, db *sql.DB, opts wire.Options) (bool, error) {
	j, err := claimPackageWork(ctx, db, opts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task, cancel := context.WithTimeout(ctx, 175*time.Second)
	defer cancel()
	var tx *sql.Tx
	if j.setup == nil && (j.kind == "copy" || j.kind == "extract" || j.kind == "image") &&
		(j.stores.source.IsNative() || j.stores.target.IsNative()) {
		// Both streams share one connection even when every worker owns a
		// cursor. Local target writes and the successful receipt commit together.
		tx, err = db.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
		j.stores.source = j.stores.source.WithTx(tx)
		j.stores.target = j.stores.target.WithTx(tx)
	}
	presence := ""
	if j.field == "iscurrpackexist" || j.middle != nil || j.sameStore != nil {
		j.sourcePresence = &presence
	}
	var ok bool
	var message string
	if j.setup == nil && j.sameStore != nil {
		err = j.executeSameStoreCopy(task, db)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, errArtifactReceiptUnconfirmed) {
			return true, nil
		}
		ok, message = err == nil, "同仓库制品字节和 SHA-256 已复核"
		if err != nil {
			message = err.Error()
		}
	} else if j.setup == nil && j.middle != nil {
		err = j.executeMiddleImageCopy(task, db)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, errArtifactReceiptUnconfirmed) {
			// Keep the expected bytes and active lease for reconciliation.
			return true, nil
		}
		ok, message = err == nil, "镜像中间制品的字节和 SHA-256 已复核"
		if err != nil {
			message = err.Error()
		}
	} else {
		ok, message = j.execute(task)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if !ok && tx != nil {
		if err = tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return false, err
		}
		tx = nil
	}
	if tx == nil {
		tx, err = db.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
	}
	var old string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(i.metadata->>'log','') FROM `+hiopsstore.LegacyTablePrefix+`package_work w JOIN `+hiopsstore.LegacyTablePrefix+`package_items i ON i.id=w.item
 WHERE w.item=$1 AND w.field=$2 AND w.claim=$3 FOR UPDATE OF w,i`, j.item, j.field, j.token).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	log := map[string]any{}
	if old != "" {
		if json.Unmarshal([]byte(old), &log) != nil || log == nil {
			log = map[string]any{"previous": old}
		}
	}
	log[time.Now().UTC().Format(time.RFC3339Nano)] = []string{message}
	_, err = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_items SET metadata=(metadata - CASE WHEN $2='ismidpackexist'
 THEN '_middleImageCopy' ELSE '' END - $6::text)||jsonb_build_object($2::text,$3::text,'log',$4::text)
 || CASE WHEN $5::text<>'' AND coalesce(metadata->>'isorigpackexist','') NOT IN ('2','3')
 THEN jsonb_build_object('isorigpackexist',$5::text) ELSE '{}'::jsonb END WHERE id=$1`, j.item, j.field, packageExistence(ok), wire.Document(log), presence, sameStoreReceiptField(j))
	if err == nil && ok && (j.kind == "copy" || j.kind == "extract" || j.kind == "image") {
		err = registerKittingArtifactTx(ctx, tx, j)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM "+hiopsstore.LegacyTablePrefix+"package_work WHERE item=$1 AND field=$2 AND claim=$3", j.item, j.field, j.token)
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func registerKittingArtifactTx(ctx context.Context, tx *sql.Tx, j packageJob) error {
	var hasTable bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('software_artifacts') IS NOT NULL`).Scan(&hasTable); err != nil || !hasTable {
		return err
	}
	var name, fileType, versionName, projectID, actorName string
	err := tx.QueryRowContext(ctx, `SELECT
 coalesce(i.metadata->>'name', ''),
 coalesce(i.metadata->>'type', ''),
 coalesce(v.metadata->>'version', ''),
 coalesce(v.metadata->>'projectId', ''),
 coalesce(v.metadata->>'createdBy', 'kitting')
 FROM `+hiopsstore.LegacyTablePrefix+`package_items i
 JOIN `+hiopsstore.LegacyTablePrefix+`package_versions v ON v.id = i.version_id
 WHERE i.id = $1`, j.item).Scan(&name, &fileType, &versionName, &projectID, &actorName)
	if err != nil {
		return err
	}
	if name == "" {
		name = path.Base(j.dst)
	}
	storageKind := "object_store"
	if j.kind == "image" {
		storageKind = "registry"
	} else if j.stores.target.IsNative() || j.stores.targetDir != "" {
		storageKind = "local"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, storage_kind, storage_location,
 source, file_type, metadata, created_by, updated_by
) VALUES($1,$2,$2,'kitting',$3,$4,$3,$5,$6,'KittingImport',$7,jsonb_build_object('kittingItemId',$8::text,'kittingVersionId',$9::text,'workKind',$10::text),$11,$11)
ON CONFLICT(id) DO UPDATE SET
 storage_kind=EXCLUDED.storage_kind,
 storage_location=EXCLUDED.storage_location,
 version=EXCLUDED.version,
 updated_by=EXCLUDED.updated_by,
 updated_at=now()`,
		"kit:"+j.item, projectID, name, versionName, storageKind, j.dst, fileType, j.item, j.version, j.kind, actorName)
	return err
}

// PackageJob wraps a claimed or standalone kitting transfer job for external callers and black-box tests.
type PackageJob struct {
	job packageJob
}

// PackageJobSpec configures a standalone PackageJob.
type PackageJobSpec struct {
	SourceDir    string
	Src          string
	Dst          string
	Kind         string
	TargetDir    string
	TargetBucket string
	Target       objectstore.ObjectStore
}

func NewPackageJob(spec PackageJobSpec) PackageJob {
	return PackageJob{job: packageJob{
		sourceDir: spec.SourceDir,
		src:       spec.Src,
		dst:       spec.Dst,
		kind:      spec.Kind,
		stores: packageStores{
			targetDir: spec.TargetDir,
			to:        spec.TargetBucket,
			target:    spec.Target,
		},
	}}
}

func ClaimPackageWork(ctx context.Context, db *sql.DB, opts wire.Options) (PackageJob, error) {
	j, err := claimPackageWork(ctx, db, opts)
	return PackageJob{job: j}, err
}

func (p PackageJob) Token() string                              { return p.job.token }
func (p PackageJob) Field() string                              { return p.job.field }
func (p PackageJob) IsSameStore() bool                          { return p.job.sameStore != nil }
func (p PackageJob) SetupErr() error                            { return p.job.setup }
func (p PackageJob) Execute(ctx context.Context) (bool, string) { return p.job.execute(ctx) }
func (p PackageJob) ExecuteSameStoreCopy(ctx context.Context, db *sql.DB) error {
	return p.job.executeSameStoreCopy(ctx, db)
}
func (p PackageJob) PublishVerifiedArtifact(ctx context.Context, key string, size int64, digest [32]byte, open func() (io.ReadCloser, error)) error {
	return p.job.publishVerifiedArtifact(ctx, key, size, digest, open)
}
