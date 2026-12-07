package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
)

const esModelTaskFamily = "dp_appmodel_task_t"

type esImportRelations struct {
	app   string
	apps  map[string]bool
	batch map[esImportKey]*esImportHit
	cache map[esImportKey]*esImportHit
}

func validateESImportRelations(ctx context.Context, tx *sql.Tx, app string, apps map[string]bool, hits []*esImportHit) error {
	r := esImportRelations{app: app, apps: apps, batch: map[esImportKey]*esImportHit{}, cache: map[esImportKey]*esImportHit{}}
	for _, h := range hits {
		r.batch[h.key] = h
		h.sourceApp = h.doc.string("appId")
		if h.sourceApp != "" && !apps[h.sourceApp] {
			return esImportError(h, "原应用没有明确映射到目标环境")
		}
	}
	for _, family := range []string{modelJobFamily, esModelTaskFamily} {
		for _, h := range hits {
			if h.key.family != family {
				continue
			}
			if err := r.resolveOwner(ctx, tx, h); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *esImportRelations) resolveOwner(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	if h.key.family == modelJobFamily {
		if h.sourceApp == "" {
			return esImportError(h, "父文档缺少明确的原应用")
		}
	}
	if h.key.family == modelJobFamily && h.doc.string("parentId") != "" {
		key := esImportKey{modelJobFamily, h.doc.string("parentId")}
		visited := map[esImportKey]bool{h.key: true}
		for key.id != "" {
			if visited[key] || len(visited) > 64 {
				return esImportError(h, "模型作业父链有循环或超限")
			}
			visited[key] = true
			parent, err := r.lookup(ctx, tx, key)
			if err != nil || parent == nil || parent.sourceApp != h.sourceApp ||
				(parent.doc.string("opsId") != "" && parent.doc.string("opsId") != h.doc.string("opsId")) {
				return esImportError(h, "模型作业父链缺失或与原归属冲突")
			}
			key.id = parent.doc.string("parentId")
		}
	}
	if h.key.family != esModelTaskFamily {
		return nil
	}
	parentKey := esImportKey{modelJobFamily, h.doc.string("jobId")}
	parent, err := r.lookup(ctx, tx, parentKey)
	if err != nil || parent == nil || parent.sourceApp == "" {
		return esImportError(h, "步骤缺少本环境唯一父文档")
	}
	if h.sourceApp != "" && h.sourceApp != parent.sourceApp {
		return esImportError(h, "步骤与父文档的原应用不一致")
	}
	h.sourceApp = parent.sourceApp
	return nil
}

func (r *esImportRelations) lookup(ctx context.Context, tx *sql.Tx, key esImportKey) (*esImportHit, error) {
	if !validCloudComputeID(key.id) {
		return nil, errors.New("原关联 ID 无效")
	}
	if h, ok := r.batch[key]; ok {
		return h, nil
	}
	if h, ok := r.cache[key]; ok {
		return h, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", key.family, key.id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		r.cache[key] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	doc, err := decodeDocument(raw)
	if err != nil || doc.string("appId") != r.app || !r.apps[doc.string("esImportSourceApp")] {
		return nil, errors.New("已存关联记录无明确导入归属")
	}
	h := &esImportHit{key: key, doc: doc, sourceApp: doc.string("esImportSourceApp")}
	r.cache[key] = h
	return h, nil
}
