package kitting

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/delivery/wire"
	"hiops/internal/software"
	"hiops/internal/store"
)

func RegisterImagePublication(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	s.FoundationRoute(m, wrap, "POST", "project/uploadImage", false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
		return queueKittingImages(tx, r, in, opts)
	})
}

func queueKittingImages(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options) (wire.Object, error) {
	ctx := r.Context()
	version := wire.Str(in["versionId"])
	entries, ok := in["data"].([]any)
	if !catalog.KittingID.MatchString(version) || !ok || len(entries) == 0 || len(entries) > catalog.MaxKittingArtifacts {
		return nil, wire.RuleArgumentError("制品版本及上传镜像不能为空或无效")
	}
	_, err := lockKittingVersion(ctx, tx, version)
	if err != nil {
		return nil, err
	}
	if _, _, err = openKittingMoveStores(ctx, tx, version, opts, false); err != nil {
		return nil, wire.RuleArgumentError("已登记制品源不可用")
	}
	seen := map[string]bool{}
	queued := 0
	for _, entry := range entries {
		row := wire.AsObject(entry)
		id := wire.Str(row["id"])
		if !catalog.KittingID.MatchString(id) {
			return nil, wire.RuleArgumentError("镜像条目标识无效")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		saved, err := registeredItem(tx, ctx, version, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wire.RuleArgumentError("当前工程未登记该镜像")
		}
		if err != nil {
			return nil, err
		}
		if wire.Str(saved["type"]) != "docker-image" || !wire.ValidTemplatePath(wire.Str(saved["origpath"])) {
			return nil, wire.RuleArgumentError("所选制品不是已登记的标准镜像归档")
		}
		reference := wire.Str(saved["currpath"])
		if _, err = imageRegistryForVersion(ctx, tx, opts, version, reference, false); err != nil {
			return nil, wire.RuleArgumentError(err.Error())
		}
		switch wire.Str(saved["iscurrpackexist"]) {
		case "2", "3":
			continue
		}
		if err = enqueuePackageWork(ctx, tx, id, "iscurrpackexist", "image", wire.Str(saved["origpath"]), reference); err != nil {
			return nil, err
		}
		queued++
	}
	return wire.Object{"id": version, "count": queued}, nil
}

func imageRegistryForVersion(ctx context.Context, tx *sql.Tx, opts wire.Options, version, ref string, authenticate bool) (*oci.ImageRegistry, error) {
	var repo, namespace, pinnedURL, pinnedNamespace string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(c.image_repo,''),coalesce(c.image_orga,''),
 coalesce(v.metadata->>'registryURL',''),coalesce(v.metadata->>'registryNamespace','')
 FROM `+store.LegacyTablePrefix+`package_versions v LEFT JOIN ops_project_category_t c ON c.projectcode=v.metadata->>'projectcode'
 WHERE v.id=$1`, version).Scan(&repo, &namespace, &pinnedURL, &pinnedNamespace)
	if err != nil {
		return nil, err
	}
	registration, err := opts.EnvironmentRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	allowHTTP := registration.AllowInsecureHTTP || opts.KittingRegistryAllowInsecureHTTP
	caCert := strings.TrimSpace(registration.CACertPEM)
	if caCert == "" {
		caCert = strings.TrimSpace(opts.KittingRegistryCACertPEM)
	}
	target := registration.Target
	if repo != "" || namespace != "" {
		target = wire.RegistryTarget{URL: repo, Namespace: namespace}
	}
	target, err = oci.NormalizeRegistryTargetWithOptions(target.URL, target.Namespace, allowHTTP)
	if err != nil {
		return nil, err
	}
	if pinnedURL != "" || pinnedNamespace != "" {
		pinned, err := oci.NormalizeRegistryTargetWithOptions(pinnedURL, pinnedNamespace, allowHTTP)
		if err != nil || pinned != target {
			return nil, errors.New("镜像仓库或命名空间已变更，请重新解析制品")
		}
	}
	// Check the actual reference before reading credentials at all.
	registry, err := oci.OpenImageRegistryWithOptions(target.URL, target.Namespace, ref, "", caCert, allowHTTP)
	if err != nil || !authenticate || registration.Credentials == nil {
		return registry, err
	}
	credentials, err := registration.Credentials(target)
	if err != nil {
		return nil, err
	}
	if err := registry.Authenticate(credentials, caCert); err != nil {
		return nil, err
	}
	return registry, nil
}

func kittingImageArchitecture(category string) string {
	category = strings.ToLower(category)
	if strings.Contains(category, "arm") {
		return "arm64"
	}
	if strings.Contains(category, "x86") || strings.Contains(category, "amd") {
		return "amd64"
	}
	return ""
}

func (j packageJob) executeKittingImage(ctx context.Context) (bool, string) {
	if j.imageRegistry == nil {
		return false, "制品镜像仓库未配置"
	}
	body, size, err := j.openMoveSource(ctx)
	if err != nil {
		return false, "源镜像归档读取失败"
	}
	defer body.Close()
	if size > oci.MaxImageArchiveBytes {
		return false, "镜像归档超出大小上限"
	}
	staging, release, err := software.NewDownloadStage()
	if err != nil {
		return false, "镜像私有暂存目录不可用"
	}
	defer release()
	remaining := oci.MaxImageArchiveBytes * 4
	image, err := oci.StageDockerArchive(ctx, body, staging, j.imageArchitecture, &remaining, j.layerRecovery(ctx, staging, &remaining))
	if err != nil {
		if errors.Is(err, errMissingKittingLayer) {
			return false, err.Error()
		}
		return false, "镜像归档格式、架构或摘要校验失败"
	}
	if err = j.imageRegistry.Publish(ctx, image); err != nil {
		return false, err.Error()
	}
	return true, "镜像仓库已确认清单和内容层摘要"
}
