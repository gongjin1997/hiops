package kitting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/manifestdigest"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
)

type kittingMoveSelection struct {
	valid           int
	already         int
	outOfScope      int
	requiresRestore int
}

func RegisterKittingMove(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	for _, operation := range []string{"items-process", "autoMove"} {
		s.FoundationRoute(m, wrap, "POST", "project/"+operation, false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
			id := catalog.FirstKittingValue(in, "projectId", "id", "versionid")
			category := catalog.FirstKittingValue(in, "projectCode", "projectcode")
			if operation == "items-process" && category == "" {
				return nil, wire.RuleArgumentError("参数 projectCode 和 projectId 不能为空")
			}
			return queueKittingMove(tx, r, opts, id, category, "", operation)
		})
	}
	wire.Mount(m, wrap, wire.RuleModelPrefix+"manage", []wire.Route{
		{Method: "POST", Suffix: "/push", Body: true, Invoke: func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
			return modelMoveKitting(tx, r, in, opts, "push")
		}},
		{Method: "POST", Suffix: "/retry", Body: true, Invoke: func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
			return modelMoveKitting(tx, r, in, opts, "retry")
		}},
	}, base, opts.Storage)
}

func modelMoveKitting(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options, mode string) (wire.Result, error) {
	version := wire.Str(in["version"])
	if !catalog.KittingVersion.MatchString(version) {
		return catalog.KittingBad("工程版本号无效"), nil
	}
	data, err := queueKittingMove(tx, r, opts, wire.Str(in["projectId"]), "", version, mode)
	if err != nil {
		var argument wire.RuleArgumentError
		if errors.As(err, &argument) {
			return catalog.KittingBad(argument.Error()), nil
		}
		return wire.DBError(), err
	}
	return wire.Success(data), nil
}

func queueKittingMove(tx *sql.Tx, r *http.Request, opts wire.Options, id, category, version, mode string) (wire.Object, error) {
	if !catalog.KittingID.MatchString(id) {
		return nil, wire.RuleArgumentError("工程版本编号无效")
	}
	ctx := r.Context()
	meta, err := lockKittingVersion(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if (category != "" && category != wire.Str(meta["projectcode"])) || (version != "" && version != wire.Str(meta["version"])) {
		return nil, wire.RuleArgumentError("工程版本或分类与已登记制品不匹配")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,metadata FROM `+store.LegacyTablePrefix+`package_items
 WHERE version_id=$1 ORDER BY sequence_no,id LIMIT 1025 FOR UPDATE`, id)
	if err != nil {
		return nil, err
	}
	type itemRow struct {
		id       string
		metadata wire.Object
	}
	items := []itemRow{}
	for rows.Next() {
		var item itemRow
		var raw []byte
		if err = rows.Scan(&item.id, &raw); err == nil {
			err = json.Unmarshal(raw, &item.metadata)
		}
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if len(items) == 0 || len(items) > catalog.MaxKittingArtifacts {
		return nil, wire.RuleArgumentError("没有可搬运的制品，或条目数量超过上限")
	}
	var declaredArtifacts []manifestdigest.Artifact
	for _, item := range items {
		_, src, _, _, eligible := kittingMoveItem(item.metadata, mode)
		if !eligible {
			continue
		}
		sha := strings.TrimSpace(wire.Str(item.metadata["checksumSha256"]))
		if sha == "" {
			continue
		}
		if wire.Str(item.metadata["isorigpackexist"]) == "0" {
			return nil, wire.RuleArgumentError("源制品检查未通过（摘要不一致或不可用），无法推送：" + src)
		}
		declaredArtifacts = append(declaredArtifacts, manifestdigest.Artifact{
			Path:   filepath.FromSlash(src),
			SHA256: sha,
			MD5:    wire.Str(item.metadata["checksumMd5"]),
		})
	}
	if len(declaredArtifacts) > 0 && opts.VersionSourceDir != "" {
		root, err := os.OpenRoot(opts.VersionSourceDir)
		if err != nil {
			return nil, wire.RuleArgumentError("无法打开齐套挂载目录以校验制品摘要")
		}
		defer root.Close()
		if res := manifestdigest.Verify(root, declaredArtifacts); !res.OK() {
			return nil, wire.RuleArgumentError("制品摘要校验失败，无法推送：" + res.Problems[0].String())
		}
	}
	var staged kittingMoveSelection
	var middleBinding string
	var queuedMiddle int
	needObjectTarget := false
	var sameStores packageStores
	var sameRepo bool
	if mode == "autoMove" && wire.Str(meta["projectcode"]) != "" && wire.Str(meta["operateType"]) != "revert" {
		if stores, err := storedPackageSources(ctx, tx, id, opts, true); err == nil && stores.source.SameRemoteRepository(stores.target) {
			sameStores, sameRepo = stores, true
		}
	}
	for _, item := range items {
		kind, src, dst, field, eligible := kittingMoveItem(item.metadata, mode)
		if !eligible {
			staged.outOfScope++
			continue
		}
		middle := mode == "autoMove" && isFullFoundationImage(meta, item.metadata)
		if middle {
			if middleBinding == "" {
				stores, err := storedPackageSources(ctx, tx, id, opts, true)
				if err != nil {
					return nil, wire.RuleArgumentError("未登记镜像中间制品的源或目标存储桶")
				}
				middleBinding = stores.binding
			}
			var added bool
			var err error
			if sameRepo && !strings.HasSuffix(src, "/") {
				added, err = queueSameStoreCopy(ctx, tx, item.id, "ismidpackexist", src, wire.Str(item.metadata["mediumpath"]), sameStores.binding)
			} else {
				added, err = queueMiddleImageCopy(ctx, tx, item.id, src, wire.Str(item.metadata["mediumpath"]), middleBinding)
			}
			if err != nil {
				return nil, err
			}
			if added {
				queuedMiddle++
			}
		}
		state := wire.Str(item.metadata[field])
		if state == "2" || state == "3" || (mode == "items-process" && state == "1") {
			staged.already++
			continue
		}
		if mode == "retry" && state != "0" {
			staged.outOfScope++
			continue
		}
		original, current := wire.Str(item.metadata["origpath"]), wire.Str(item.metadata["currpath"])
		prefix := strings.HasSuffix(original, "/") && strings.HasSuffix(current, "/")
		if sameRepo && kind != "image" && ((kind == "copy" && !strings.HasSuffix(original, "/")) ||
			(prefix && ((kind == "copy" && wire.Str(item.metadata["iszippack"]) != "1") || (kind == "extract" && wire.Str(item.metadata["isorigpackexist"]) == "1")))) {
			if _, err = queueSameStoreCopy(ctx, tx, item.id, field, original, current, sameStores.binding); err != nil {
				return nil, err
			}
			needObjectTarget = true
			staged.valid++
			continue
		}
		if !wire.ValidTemplatePath(src) || (kind != "image" && !wire.ValidTemplatePath(dst)) {
			return nil, wire.RuleArgumentError("制品的源或目标路径无效")
		}
		if kind == "image" {
			restore := wire.Str(meta["operateType"]) == "revert" || wire.Str(item.metadata["requiresRestore"]) == "1"
			if restore {
				staged.requiresRestore++
			}
			if _, err = imageRegistryForVersion(ctx, tx, opts, id, dst, false); err != nil {
				// The original full-image object-store copy runs independently of
				// the image registry, whose work reports its own status.
				if !middle {
					if restore {
						continue
					}
					return nil, wire.RuleArgumentError(err.Error())
				}
			}
		}
		if err = enqueuePackageWork(ctx, tx, item.id, field, kind, src, dst); err != nil {
			return nil, err
		}
		needObjectTarget = needObjectTarget || kittingNeedsObjectTarget(kind, field)
		staged.valid++
	}
	if _, _, err = openKittingMoveStores(ctx, tx, id, opts, needObjectTarget); err != nil {
		return nil, wire.RuleArgumentError("未登记本次搬运需要的制品源或目标仓库")
	}
	out := wire.Object{"id": id, "count": staged.valid, "pendingOrComplete": staged.already, "skipped": staged.outOfScope, "requiresRestore": staged.requiresRestore}
	if middleBinding != "" {
		out["middleQueued"] = queuedMiddle
	}
	return out, nil
}

func lockKittingVersion(ctx context.Context, tx *sql.Tx, id string) (wire.Object, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT metadata FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wire.RuleArgumentError("没有项目版本信息！")
	}
	if err != nil {
		return nil, err
	}
	var row wire.Object
	err = json.Unmarshal(raw, &row)
	return row, err
}

func kittingMoveItem(row wire.Object, mode string) (kind, source, destination, field string, eligible bool) {
	kind, source, field = "copy", wire.Str(row["origpath"]), "iscurrpackexist"
	destination = wire.Str(row["currpath"])
	isImage := wire.Str(row["type"]) == "docker-image"
	zipStored := wire.Str(row["iszippack"]) == "1" && (strings.EqualFold(path.Ext(source), ".zip") || strings.HasSuffix(source, "/"))
	category := wire.Str(row["packcate"])
	noUnzip := wire.Str(row["schematar"]) == "NZ" && (category != "" && category != "-1" || strings.HasSuffix(wire.Str(row["tagInfo"]), "&NZ"))
	isZip := zipStored && (mode == "items-process" || !noUnzip)
	if zipStored && strings.HasSuffix(source, "/") {
		source = strings.TrimSuffix(source, "/") + ".zip"
	}
	if mode == "items-process" {
		if !isZip || isImage {
			return "", "", "", "", false
		}
		return "extract", source, strings.TrimSuffix(source, path.Ext(source)), "isorigpackexist", true
	}
	if isImage {
		switch mode {
		case "autoMove", "push", "retry":
			kind, field = "image", "iscurrpackexist"
		default:
			return "", "", "", "", false
		}
	}
	if isZip && !isImage {
		kind = "extract"
		destination = strings.TrimSuffix(strings.TrimSuffix(destination, "/"), path.Ext(destination))
	}
	return kind, source, destination, field, true
}

// Image bytes go to the registry, and source-side ZIP extraction writes to the
// originating bucket. Only the other work items need a target object store.
func kittingNeedsObjectTarget(kind, field string) bool {
	return kind != "image" && !(kind == "extract" && field == "isorigpackexist")
}

func openKittingMoveStores(ctx context.Context, tx *sql.Tx, version string, opts wire.Options, needObjectTarget bool) (packageStores, string, error) {
	opts = opts.Resolved(ctx)
	stores, err := storedPackageSources(ctx, tx, version, opts, needObjectTarget)
	if !errors.Is(err, sql.ErrNoRows) {
		return stores, "", err
	}
	// The model resolver links the version to a real environment project.
	// Its only permitted repositories are those configured for that environment.
	var modelProject bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`package_versions v JOIN legacy_deploy_project p
 ON p.id=v.id WHERE v.id=$1 AND v.metadata->>'projectId'=p.id AND coalesce(v.metadata->>'projectcode','')='')`, version).Scan(&modelProject)
	if err != nil {
		return stores, "", err
	}
	stores = packageStores{source: opts.Storage, target: opts.Storage, from: opts.VersionSourceBucket, to: opts.Storage.DefaultBucket, targetDir: opts.TemplateTargetDir}
	if !modelProject || opts.VersionSourceDir == "" && (!stores.source.Configured() || stores.from == "") ||
		needObjectTarget && (stores.targetDir == "" && (!stores.target.Configured() || stores.to == "")) {
		return stores, "", wire.RuleArgumentError("工程制品源或目标仓库未配置")
	}
	return stores, opts.VersionSourceDir, nil
}

// MoveItem resolves the kitting work kind, source, destination, status field,
// and eligibility for a single package item row.
func MoveItem(row wire.Object, mode string) (kind, source, destination, field string, eligible bool) {
	return kittingMoveItem(row, mode)
}
