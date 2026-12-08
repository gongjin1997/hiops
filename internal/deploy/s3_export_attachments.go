package deploy

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
	"strings"
)

func (s service) prepareJSONExportAttachments(ctx context.Context, tx *sql.Tx, app string, items []document, group bool) ([]objectToPush, error) {
	var out []objectToPush
	seen := map[string]bool{}
	total := 0
	var prefix string
	var disabled bool
	if group {
		value, err := s.releaseSetting(ctx, tx, httpx.LegacyDisableUploadSetting)
		if err != nil {
			return nil, err
		}
		disabled = strings.EqualFold(value, "true")
		version, err := s.releaseSetting(ctx, tx, "releaseVersion")
		if err != nil {
			return nil, err
		}
		if version != "" {
			prefix, err = templateRoot(app, version)
			if err != nil {
				return nil, err
			}
			prefix = strings.TrimSuffix(prefix, "templates/")
		}
	}
	for _, item := range items {
		destination := prefix
		hasLocal := false
		for _, step := range item.objects("steps") {
			if field := attachmentField(step); field != "" && !externalAttachment(step.string(field)) && (!group || step.string("kittingFile") == "") {
				if disabled {
					return nil, modelError("当前环境字典禁止上传第三方制品附件")
				}
				hasLocal = true
				if !s.store.Configured() || s.store.DefaultBucket == "" {
					return nil, modelError("含本地附件的 JSON 导出需要配置对象存储，可使用 ZIP 导出")
				}
				var err error
				if destination == "" {
					destination, err = templateRoot(app, "")
				}
				if err != nil {
					return nil, err
				}
				break
			}
		}
		if !hasLocal {
			continue
		}
		objects, err := prepareModelAttachments(ctx, tx, destination, app, item, group)
		if err != nil {
			return nil, err
		}
		for _, object := range objects {
			if seen[object.key] {
				continue
			}
			total += len(object.body)
			if total > maxJSONBundleAttachments || len(out) >= 256 {
				return nil, modelError("JSON 附件数量或总大小超过导出限制")
			}
			seen[object.key] = true
			out = append(out, object)
		}
	}
	return out, nil
}

func (s service) publishJSONExportAttachments(ctx context.Context, owner string, objects []objectToPush) error {
	s.store = s.store.WithOwner(owner)
	for _, object := range objects {
		if err := s.store.Put(ctx, "", object.key, object.contentType, object.body); err != nil {
			return modelError("JSON 附件上传对象存储失败")
		}
	}
	return nil
}
