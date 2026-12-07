package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const esModelTaskFamily = "dp_appmodel_task_t"

type esImportRelations struct {
	app    string
	apps   map[string]bool
	batch  map[esImportKey]*esImportHit
	cache  map[esImportKey]*esImportHit
	claims map[esImportKey]*esImportHit
}

func validateESImportRelations(ctx context.Context, tx *sql.Tx, app string, apps map[string]bool, hits []*esImportHit) error {
	r := esImportRelations{app: app, apps: apps, batch: map[esImportKey]*esImportHit{}, cache: map[esImportKey]*esImportHit{}, claims: map[esImportKey]*esImportHit{}}
	for _, h := range hits {
		r.batch[h.key] = h
		h.sourceApp = h.doc.string("appId")
		if h.key.family == ec2TaskFamily {
			creator := h.doc.string("createdAppid")
			if h.sourceApp != "" && creator != "" && h.sourceApp != creator {
				return esImportError(h, "计算文档原应用不一致")
			}
			if creator != "" {
				h.sourceApp = creator
			}
		}
		if h.sourceApp != "" && !apps[h.sourceApp] {
			return esImportError(h, "原应用没有明确映射到目标环境")
		}
	}
	// Parents are resolved before children regardless of input order.
	for _, family := range []string{resourceOrderFamily, modelJobFamily, resourceTaskFamily, esModelTaskFamily} {
		for _, h := range hits {
			if h.key.family != family {
				continue
			}
			if err := r.resolveOwner(ctx, tx, h); err != nil {
				return err
			}
		}
	}
	for _, h := range hits {
		if h.key.family == taskLogFamily {
			if err := r.resolveGaussLog(ctx, tx, h); err != nil {
				return err
			}
		} else if h.key.family == resourceTaskFamily {
			if err := r.checkReceipt(ctx, tx, h); err != nil {
				return err
			}
		} else if id := h.doc.string(historicalDNSDeployID); id != "" {
			key := esImportKey{historicalDNSDeployID, h.sourceApp + "\x00" + id}
			if r.claims[key] != nil {
				return esImportError(h, "同一 DNS 受理编号被多个原步骤认领")
			}
			r.claims[key] = h
			claimed, err := historicalDNSReceiptClaimed(ctx, tx, r.app, h.sourceApp, h.key.id, id)
			if err != nil {
				return err
			}
			if claimed {
				return esImportError(h, "同一 DNS 受理编号已关联另一归档步骤")
			}
		}
	}
	for _, h := range hits {
		if h.key.family == ec2TaskFamily {
			if err := r.resolveComputeOwner(ctx, tx, h); err != nil {
				return err
			}
		} else if h.key.family == modelJobFamily {
			if err := r.checkPriorReceiptClaim(ctx, tx, h); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *esImportRelations) checkPriorReceiptClaim(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	rows, err := tx.QueryContext(ctx, "SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'esImportReceiptFamily'=$3 AND payload->>'esImportReceiptID'=$4 LIMIT 2",
		resourceTaskFamily, r.app, h.key.family, h.key.id)
	if err != nil {
		return err
	}
	prior, err := readDocuments(rows, "taskId")
	if err != nil {
		return err
	}
	if len(prior) > 1 {
		return esImportError(h, "回执已被多个历史步骤认领")
	}
	for _, doc := range prior {
		source := doc.string("esImportSourceApp")
		if !r.apps[source] {
			return esImportError(h, "回执的原步骤需要应用映射")
		}
		body, err := readResourceExecution(doc)
		if err != nil {
			return esImportError(h, "已存原步骤回执无效")
		}
		old := &esImportHit{line: h.line, key: esImportKey{resourceTaskFamily, doc.string("taskId")}, doc: doc, sourceApp: source}
		if err := r.validateReceipt(old, body, h); err != nil {
			return err
		}
		if h.key.family == ec2TaskFamily {
			h.sourceApp = source
		}
	}
	return nil
}

func (r *esImportRelations) resolveOwner(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	if h.key.family == resourceOrderFamily || h.key.family == modelJobFamily {
		if h.sourceApp == "" {
			return esImportError(h, "父文档缺少明确的原应用")
		}
	}
	if ops := h.doc.string("opsId"); ops != "" && h.key.family == modelJobFamily {
		// A model job can represent an independent run. An explicit opsId
		// is a claimed original resource order, so verify if it is present.
		if _, err := r.lookup(ctx, tx, esImportKey{resourceOrderFamily, ops}); err != nil {
			return esImportError(h, "模型作业父订单与目标环境冲突")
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
	var parentKey esImportKey
	switch h.key.family {
	case resourceTaskFamily:
		parentKey = esImportKey{resourceOrderFamily, h.doc.string("opsId")}
	case esModelTaskFamily:
		parentKey = esImportKey{modelJobFamily, h.doc.string("jobId")}
	default:
		return nil
	}
	parent, err := r.lookup(ctx, tx, parentKey)
	if err != nil || parent == nil || parent.sourceApp == "" {
		return esImportError(h, "步骤缺少本环境唯一父文档")
	}
	if h.sourceApp != "" && h.sourceApp != parent.sourceApp {
		return esImportError(h, "步骤与父文档的原应用不一致")
	}
	if h.key.family == esModelTaskFamily && h.doc.string("opsId") != "" &&
		h.doc.string("opsId") != parent.doc.string("opsId") {
		return esImportError(h, "模型步骤与作业的原订单不一致")
	}
	h.sourceApp = parent.sourceApp
	return nil
}

func (r *esImportRelations) lookup(ctx context.Context, tx *sql.Tx, key esImportKey) (*esImportHit, error) {
	if !validHistoricalEC2ID(key.id) {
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

func esImportReceiptFamily(kind string) string {
	switch kind {
	case "resouce_apply_E4x", "resouce_apply_Master", "createHedsEC2":
		return ec2TaskFamily
	case "deployApp":
		return modelJobFamily
	}
	return ""
}

func (r *esImportRelations) checkReceipt(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	body, err := readResourceExecution(h.doc)
	if err != nil {
		return esImportError(h, "原资源步骤 execBody 无效")
	}
	if ref := h.doc.string("csbOrderReceipt"); ref != "" {
		key := esImportKey{csbResourceExecutor, h.sourceApp + "\x00" + ref}
		if other := r.claims[key]; other != nil && other.key != h.key {
			return esImportError(h, "同一 CSB 编号被多个原步骤认领")
		}
		r.claims[key] = h
		other, err := csbReceiptClaimed(ctx, tx, r.app, h.sourceApp, h.key.id, ref)
		if err != nil {
			return err
		}
		if other {
			return esImportError(h, "同一 CSB 编号已被另一原步骤认领")
		}
	}
	family := esImportReceiptFamily(h.doc.string("taskType"))
	if family == "" {
		return nil
	}
	if family == modelJobFamily && h.csbDeployJob != "" {
		// Explicit InitEnv job links retain their earlier projection.
		// The original CSB adapter sends no opsId or model fields in execBody.
		if body.string("appid") == "" && body.string("appModuleId") == "" && body.string("opsId") == "" {
			for _, key := range []string{"taskId", "job_id", "jobId"} {
				if body.string(key) != "" {
					return esImportError(h, "原部署回执与其他原业务关联冲突")
				}
			}
			return nil
		}
		for _, key := range []string{"taskId", "job_id", "jobId"} {
			if ref := body.string(key); ref != "" && ref != h.csbDeployJob {
				return esImportError(h, "原部署回执与其他原业务关联冲突")
			}
		}
		h.csbDeployJob = ""
	}
	ref := ""
	for _, data := range []document{body, objectField(h.doc, "execResult")} {
		for _, field := range []string{"taskId", "job_id", "jobId"} {
			value := data.string(field)
			if value == "" {
				continue
			}
			if !validHistoricalEC2ID(value) || ref != "" && ref != value {
				return esImportError(h, "步骤内存在不一致的受理编号")
			}
			ref = value
		}
	}
	if ref == "" {
		return nil
	}
	key := esImportKey{family, ref}
	// Store the exact original link separately from mutable runtime views.
	h.doc["esImportReceiptID"] = ref
	h.doc["esImportReceiptFamily"] = family
	if other := r.claims[key]; other != nil && other.key != h.key {
		return esImportError(h, "同一回执被多个原步骤认领")
	}
	r.claims[key] = h
	if owner := body.string("opsId"); owner != "" && owner != h.doc.string("opsId") {
		return esImportError(h, "资源步骤回执指向另一原订单")
	}
	if family == modelJobFamily {
		if !r.apps[body.string("appid")] || !validHistoricalEC2ID(body.string("appModuleId")) {
			return esImportError(h, "部署步骤缺少明确的原应用或模板")
		}
		h.doc["esImportModelSourceApp"] = body.string("appid")
	}
	var claimed bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id<>$2 AND payload->>'appId'=$3 AND payload->>'esImportReceiptFamily'=$4 AND payload->>'esImportReceiptID'=$5)",
		resourceTaskFamily, h.key.id, r.app, family, ref).Scan(&claimed); err != nil {
		return err
	}
	if claimed {
		return esImportError(h, "同一回执已被另一原步骤认领")
	}
	receipt, err := r.lookup(ctx, tx, key)
	if err != nil {
		return esImportError(h, "原回执与已存记录冲突")
	}
	if receipt != nil {
		if err := r.validateReceipt(h, body, receipt); err != nil {
			return err
		}
	}
	// Use local application IDs in the normal view and retain the old value
	// for reverse validation even if the actual receipt is imported later.
	if family == modelJobFamily && body.string("appid") != r.app {
		body["appid"] = r.app
		if _, text := h.doc["execBody"].(string); text {
			raw, err := json.Marshal(body)
			if err != nil {
				return err
			}
			h.doc["execBody"] = string(raw)
		} else {
			h.doc["execBody"] = map[string]any(body)
		}
	}
	return nil
}

func (r *esImportRelations) validateReceipt(task *esImportHit, body document, receipt *esImportHit) error {
	ops := task.doc.string("opsId")
	if receipt.key.family == ec2TaskFamily {
		if source := receipt.sourceApp; source != "" && source != task.sourceApp {
			return esImportError(task, "计算回执原应用与订单不一致")
		}
		if owner := receipt.doc.string("opsId"); owner != "" && owner != ops {
			return esImportError(task, "计算回执指向另一原订单")
		}
		if step := receipt.doc.string("taskId"); step != "" && step != task.key.id && step != receipt.key.id {
			return esImportError(task, "计算回执指向另一原步骤")
		}
		return nil
	}
	if receipt.doc.string("opsId") != ops || receipt.doc.string("amId") == "" ||
		receipt.doc.string("amId") != body.string("appModuleId") ||
		receipt.doc.string("parentId") != "" ||
		(receipt.doc.string("groupId") != "" && receipt.doc.string("groupId") != ops) ||
		receipt.sourceApp != task.doc.string("esImportModelSourceApp") {
		return esImportError(task, "部署回执原应用、订单、模板或分组不一致")
	}
	return nil
}

func (r *esImportRelations) resolveComputeOwner(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	if ops := h.doc.string("opsId"); ops != "" {
		order, err := r.lookup(ctx, tx, esImportKey{resourceOrderFamily, ops})
		if err != nil || order == nil || (h.sourceApp != "" && order.sourceApp != h.sourceApp) {
			return esImportError(h, "计算文档与原父订单的归属不一致")
		}
		h.sourceApp = order.sourceApp
	}
	if task := r.claims[h.key]; task != nil {
		h.sourceApp = task.sourceApp
	}
	if err := r.checkPriorReceiptClaim(ctx, tx, h); err != nil {
		return err
	}
	if strings.TrimSpace(h.sourceApp) == "" {
		return esImportError(h, "计算回执没有可证明的原应用归属")
	}
	return nil
}
