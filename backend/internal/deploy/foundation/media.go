package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/store"
)

type FoundationFile struct {
	ID     string `json:"id" label:"本环境仓库文件编号" required:"true"`
	SHA256 string `json:"sha256" label:"文件摘要" required:"true"`
}

type FoundationMediaInput struct {
	ImageRef     string                  `json:"imageRef,omitempty" label:"离线镜像引用，包含标签和镜像摘要"`
	Distribution agentproto.LinuxRelease `json:"distribution" label:"适用发行版" required:"true"`
	Arch         string                  `json:"arch" label:"目标处理器架构" required:"true"`
	Files        []FoundationFile        `json:"files" label:"主包与离线依赖" required:"true"`
}

type FoundationMedia struct {
	ImageRef     string                      `json:"imageRef,omitempty" label:"离线镜像引用"`
	ID           string                      `json:"id" label:"介质编号"`
	Distribution agentproto.LinuxRelease     `json:"distribution" label:"适用发行版"`
	Arch         string                      `json:"arch" label:"目标处理器架构"`
	Files        []software.DistributionFile `json:"files" label:"仓库文件" required:"true"`
}

// Empty variant or build means all variants or builds of this exact
// distribution release. Within a tag, two selectors must never cover the same host.
func compatible(a, b agentproto.LinuxRelease) bool {
	overlap := func(x, y string) bool { return x == "" || y == "" || x == y }
	return a.ID == b.ID && a.Version == b.Version && overlap(a.Variant, b.Variant) && overlap(a.Build, b.Build)
}

// AddMedia is serialized by the same model lock as template creation and
// stack admission. Files cannot be added to or replaced inside an existing set.
func AddMedia(ctx context.Context, tx *sql.Tx, env, plan string, in FoundationMediaInput) (result FoundationMedia, err error) {
	p, err := Plan(ctx, tx, env, plan)
	if err != nil {
		return result, err
	}
	if !p.RequiresMedia {
		return result, ops.BasicInvalid("此安装脚本未声明 HIOPS_ARTIFACT_DIR，不需要介质")
	}
	if p.Preset == offlineImage {
		if !validImageRef(in.ImageRef) || len(in.Files) != 1 {
			return result, ops.BasicInvalid("每个离线镜像请选择一份归档并填写仓库地址、标签和 sha256 镜像摘要")
		}
	} else if in.ImageRef != "" {
		return result, ops.BasicInvalid("只有离线镜像方案需要镜像引用")
	}
	in.Distribution.ID = strings.ToLower(in.Distribution.ID)
	result = FoundationMedia{ID: store.UID(), ImageRef: in.ImageRef, Distribution: in.Distribution, Arch: software.Architecture(in.Arch)}
	if result.Arch == "" || !in.Distribution.Valid() || len(in.Files) == 0 {
		return result, ops.BasicInvalid("请填写发行版标识、版本、架构，并从软件仓库选择安装文件")
	}
	err = store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var data []byte
		if e := row.Scan(&data); e != nil {
			return e
		}
		var other agentproto.LinuxRelease
		if e := json.Unmarshal(data, &other); e != nil {
			return e
		}
		if compatible(other, result.Distribution) {
			if result.ImageRef != "" {
				return httpx.ReleaseConflict("同一平台已有该标签的镜像。内容不同时请使用新标签")
			}
			return httpx.ReleaseConflict("相同发行版、版本和架构已有适用介质，请先核对适用范围")
		}
		return nil
	}, `SELECT distribution FROM deploy_foundation_media WHERE environment_id=$1 AND template_id=$2 AND arch=$3
 AND split_part(image_ref,'@',1)=split_part($4,'@',1) AND archived_at IS NULL`, env, plan, result.Arch, result.ImageRef)
	if err != nil {
		return result, err
	}
	names := map[string]bool{}
	for _, ref := range in.Files {
		if !agentproto.ValidSHA256(ref.SHA256) {
			return result, ops.BasicInvalid("请按仓库记录核对 SHA-256")
		}
		f, e := software.ResolveDistribution(ctx, tx, env, ref.ID, ref.SHA256, true)
		if errors.Is(e, sql.ErrNoRows) {
			return result, httpx.ReleaseConflict("仓库文件已变更或不可用，请重新选择")
		}
		if e != nil {
			return result, e
		}
		if f.Platform != nil && !f.Platform.Covers(result.Distribution, result.Arch) {
			return result, ops.BasicInvalid("所选文件的发行版或架构与介质适用范围不符")
		}
		if names[f.Name] || strings.TrimSpace(f.Name) != f.Name || strings.HasPrefix(f.Name, ".") || strings.Contains(f.Name, "${") || len(f.Name) > 255 || !utf8.ValidString(f.Name) {
			return result, ops.BasicInvalid("同一套介质需要互不重复的普通文件名，不能使用隐藏文件、变量或首尾空格")
		}
		names[f.Name] = true
		result.Files = append(result.Files, f.DistributionFile)
	}
	slices.SortFunc(result.Files, func(a, b software.DistributionFile) int { return strings.Compare(a.Name, b.Name) })
	raw, _ := json.Marshal(result.Distribution)
	err = store.RequireOne(tx.ExecContext(ctx, `INSERT INTO deploy_foundation_media(environment_id,template_id,id,distribution,arch,image_ref)
 VALUES ($1,$2,$3,$4,$5,$6)`, env, plan, result.ID, raw, result.Arch, result.ImageRef))
	if err == nil {
		err = store.CopyRows(ctx, tx, "deploy_foundation_files", []string{"environment_id", "template_id", "media_id", "artifact_id", "filename", "sha256"}, result.Files, func(_ int, item software.DistributionFile) ([]any, error) {
			return []any{env, plan, result.ID, item.ID, item.Name, item.SHA256}, nil
		})
	}
	return
}

// A check-only run and the reuse of a verified instance do not need install
// files. Never invalidate a running installation by archiving its media.
func ArchiveMedia(ctx context.Context, tx *sql.Tx, env, plan, id string) error {
	if err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var status string
		if err := rows.Scan(&status); err != nil {
			return err
		}
		if !execution.IsTerminalStatus(status) {
			return httpx.ReleaseConflict("还有实例正在安装或等待核对，暂不能移出介质")
		}
		return nil
	}, `SELECT r.status `+fromInstances+`
 WHERE a.environment_id=$1 AND a.template_id=$2 AND a.media_id=$3 AND a.archived_at IS NULL
 AND d.template_revision=f.install_revision FOR SHARE OF r`, env, plan, id); err != nil {
		return err
	}
	err := store.RequireOne(tx.ExecContext(ctx, `UPDATE deploy_foundation_media m SET archived_at=now()
 FROM deploy_foundations f WHERE m.environment_id=$1 AND m.template_id=$2 AND m.id=$3 AND m.archived_at IS NULL
 AND f.environment_id=m.environment_id AND f.template_id=m.template_id AND f.archived_at IS NULL`, env, plan, id))
	if errors.Is(err, store.ErrWriteCount) {
		return staleRecord()
	}
	return err
}
