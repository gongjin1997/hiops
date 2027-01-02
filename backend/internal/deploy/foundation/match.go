package foundation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/store"
)

// Fetch complete sets together, in filename order. Never drop a stale
// dependency and return a smaller but apparently usable set.
func readMedia(ctx context.Context, q store.Queryer, env, plan string) (map[string][]FoundationMedia, error) {
	byPlan := make(map[string][]FoundationMedia)
	err := store.EachRow(ctx, q, func(row *sql.Rows) error {
		var key, id, arch, ref string
		var distribution, platformData []byte
		var file software.DistributionFile
		var valid bool
		if err := row.Scan(&key, &id, &arch, &ref, &distribution, &file.ID, &file.Name, &file.Software, &file.Version, &file.SHA256, &file.SizeBytes, &platformData, &valid); err != nil {
			return err
		}
		var err error
		file.Platform, err = software.DecodePlatform(platformData)
		if err != nil {
			return err
		}
		if !valid {
			return httpx.ReleaseConflict("安装介质与仓库记录不一致，请核对文件后重新登记")
		}
		items := byPlan[key]
		if len(items) == 0 || items[len(items)-1].ID != id {
			m := FoundationMedia{ID: id, Arch: arch, ImageRef: ref}
			if err := json.Unmarshal(distribution, &m.Distribution); err != nil {
				return err
			}
			items = append(items, m)
		}
		last := &items[len(items)-1]
		last.Files = append(last.Files, file)
		byPlan[key] = items
		return nil
	}, `SELECT m.template_id,m.id,m.arch,m.image_ref,m.distribution,a.id,x.filename,a.name,a.version,x.sha256,b.size_bytes,a.platform,
 (a.filename=x.filename AND b.sha256=x.sha256 AND b.size_bytes>0 AND b.published_at IS NOT NULL
 AND jsonb_build_object('arch',m.arch,'distribution',m.distribution) @> a.platform)
 FROM deploy_foundation_media m
 JOIN deploy_foundations f USING(environment_id,template_id)
 JOIN deploy_foundation_files x ON (x.environment_id,x.template_id,x.media_id)=(m.environment_id,m.template_id,m.id)
 JOIN software_artifacts a ON a.environment_id=x.environment_id AND a.id=x.artifact_id
 JOIN artifact_files b ON b.scope=a.file_scope AND b.id=a.file_id
 WHERE m.environment_id=$1 AND ($2='' OR m.template_id=$2) AND m.archived_at IS NULL AND f.archived_at IS NULL
 ORDER BY m.template_id,m.distribution->>'id',m.distribution->>'version',m.arch,m.image_ref,m.id,x.filename COLLATE "C"`, env, plan)
	return byPlan, err
}

func fillMedia(ctx context.Context, tx *sql.Tx, env string, plans []FoundationPlan) error {
	items, err := readMedia(ctx, tx, env, "")
	if err != nil {
		return err
	}
	for i := range plans {
		plans[i].Media = items[plans[i].ID]
	}
	return nil
}

// Pin only stable platform and path facts. A change in free space, the
// process list or report timestamp does not invalidate a confirmed install.
const installPlatform = `jsonb_build_object('nodeId',n.id,'distribution',p.distribution,'arch',p.arch,'stageRoot',e.stage_root)`

type platform struct {
	NodeID       string                  `json:"nodeId"`
	Distribution agentproto.LinuxRelease `json:"distribution"`
	Arch         string                  `json:"arch"`
	Root         string                  `json:"stageRoot"`
}

func (m FoundationMedia) matches(p platform) bool {
	target := software.TargetPlatform{Distribution: m.Distribution, Arch: m.Arch}
	return target.Covers(p.Distribution, p.Arch)
}

// With an exact platform and immutable filenames this digest can be
// independently verified by the installer using the sha256sum format.
func (m FoundationMedia) digest() string {
	h := sha256.New()
	for _, f := range m.Files {
		fmt.Fprintf(h, "%s  %s\n", f.SHA256, f.Name)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

type Installation struct {
	FoundationMedia
	Dir      string
	platform platform
}

func (a *Launch) selectMedia(ctx context.Context, q registry, env string, lock bool) (*Installation, error) {
	stmt := `SELECT ` + installPlatform + `,coalesce(n.reported_stage_access,'') FROM node_agents n
 JOIN node_reports p ON p.node_id=n.id AND p.os='linux' AND p.distribution IS NOT NULL
 JOIN env_environments e ON e.id=n.environment_id WHERE n.environment_id=$1 AND n.name=$2
 AND n.disabled_at IS NULL AND n.retired_at IS NULL`
	if lock {
		stmt += " FOR SHARE OF n,p,e"
	}
	var raw []byte
	var access string
	if err := q.QueryRowContext(ctx, stmt, env, a.host).Scan(&raw, &access); errors.Is(err, sql.ErrNoRows) {
		return nil, ops.BasicInvalid("尚无此节点的 Linux 发行版与架构，请先核对主机采集")
	} else if err != nil {
		return nil, err
	}
	var p platform
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !p.Distribution.Valid() || software.Architecture(p.Arch) == "" {
		return nil, ops.BasicInvalid("节点上报的发行版或架构不可用")
	}
	if !agentproto.ValidStageRoot(p.Root) || access == agentproto.StageAccess(p.Root, false) {
		return nil, ops.BasicInvalid("请先核对环境暂存目录和节点的写入权限")
	}
	media, err := readMedia(ctx, q, env, a.planID)
	if err != nil {
		return nil, err
	}
	var result *Installation
	for _, m := range media[a.planID] {
		if m.ImageRef != a.image || !m.matches(p) {
			continue
		}
		if result != nil {
			return nil, httpx.ReleaseConflict("有多套介质匹配该节点，请先核对适用范围")
		}
		result = &Installation{FoundationMedia: m, Dir: path.Join(p.Root, "foundation", a.ID, m.digest()), platform: p}
	}
	if result == nil {
		if a.image != "" {
			return nil, ops.BasicInvalid("没有与节点平台和镜像引用同时匹配的归档，请核对标签和镜像摘要")
		}
		return nil, ops.BasicInvalid("没有匹配该主机系统与架构的介质，请先登记安装文件")
	}
	return result, nil
}

func (a *Launch) verifyMedia(ctx context.Context, tx *sql.Tx, env string, p FoundationPlan, node string) (string, []byte, error) {
	if a.source != Install || !p.RequiresMedia {
		if a.Installation != nil {
			return "", nil, staleRecord()
		}
		return "", nil, nil
	}
	orig := a.Installation
	if orig == nil {
		return "", nil, staleRecord()
	}
	selected, err := a.selectMedia(ctx, tx, env, true)
	if err != nil {
		return "", nil, err
	}
	if selected.ID != orig.ID || selected.platform.NodeID != node || orig.platform != selected.platform || !slices.EqualFunc(orig.Files, selected.Files, software.DistributionFile.Equal) {
		return "", nil, staleRecord()
	}
	data, err := json.Marshal(selected.platform)
	return selected.ID, data, err
}
