package attachment

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func (s Service) prepareJSONExportAttachments(ctx context.Context, tx *sql.Tx, app string, items []contract.Document, group bool) ([]objectToPush, error) {
	var out []objectToPush
	seen := map[string]bool{}
	total := 0
	var prefix string
	var disabled bool
	if group {
		value, err := runconfig.New(s.Service).ReleaseSetting(ctx, tx, httpx.LegacyDisableUploadSetting)
		if err != nil {
			return nil, err
		}
		disabled = strings.EqualFold(value, "true")
		version, err := runconfig.New(s.Service).ReleaseSetting(ctx, tx, "releaseVersion")
		if err != nil {
			return nil, err
		}
		if version != "" {
			prefix, err = TemplateRoot(app, version)
			if err != nil {
				return nil, err
			}
			prefix = strings.TrimSuffix(prefix, "templates/")
		}
	}
	for _, item := range items {
		destination := prefix
		hasLocal := false
		for _, step := range item.Objects("steps") {
			if field := contract.AttachmentField(step); field != "" && !contract.ExternalAttachment(step.String(field)) && (!group || step.String("kittingFile") == "") {
				if disabled {
					return nil, contract.ModelError("当前环境字典禁止上传第三方制品附件")
				}
				hasLocal = true
				store := s.Store.Resolve(ctx)
				if !store.Configured() || store.DefaultBucket == "" {
					return nil, contract.ModelError("含本地附件的 JSON 导出需要配置对象存储，可使用 ZIP 导出")
				}
				var err error
				if destination == "" {
					destination, err = TemplateRoot(app, "")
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
			if total > MaxJSONBundleAttachments || len(out) >= 256 {
				return nil, contract.ModelError("JSON 附件数量或总大小超过导出限制")
			}
			seen[object.key] = true
			out = append(out, object)
		}
	}
	return out, nil
}

func (s Service) publishJSONExportAttachments(ctx context.Context, owner string, objects []objectToPush) error {
	s.Store = s.Store.WithOwner(owner)
	for _, object := range objects {
		if err := s.Store.Put(ctx, "", object.key, object.contentType, object.body); err != nil {
			return contract.ModelError("JSON 附件上传对象存储失败")
		}
	}
	return nil
}
