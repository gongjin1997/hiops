package attachment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/deploy/contract"
)

func prepareConfigPush(ctx context.Context, tx *sql.Tx, prefix, app, id string) (objectToPush, error) {
	data, err := ReadExportConfig(ctx, tx, app, id)
	if err != nil {
		return objectToPush{}, err
	}
	return objectToPush{key: prefix + "configs/" + id + ".json", contentType: "application/json", body: data}, nil
}

func ExportBundleConfig(ctx context.Context, tx *sql.Tx, app string, item contract.Document) error {
	id := item.String("defaultFlageId")
	if id == "" || strings.EqualFold(id, "global") {
		return nil
	}
	config, err := ReadExportConfig(ctx, tx, app, id)
	if err != nil {
		return err
	}
	item["configData"] = config
	return nil
}

func ReadExportConfig(ctx context.Context, tx *sql.Tx, app, id string) (json.RawMessage, error) {
	if !ValidObjectJSONName(id + ".json") {
		return nil, contract.ModelError("默认配置标签标识无效")
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT jsonb_build_object('confId',id,'appId',payload->'appId',
 'labelName',payload->'labelName','attribute',payload->'attribute') FROM legacy_config_center_docs
 WHERE kind='ops_configlabel_t' AND id=$1 AND payload->>'appId'=$2`, id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ModelError("默认配置标签不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	label, err := contract.DecodeDocument(raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(label.String("labelName")) == "" {
		return nil, contract.ModelError("默认配置标签名称无效")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,jsonb_build_object('name',payload->'name',
 'key',payload->'key','type',payload->'type','desc',payload->'desc','value',
 CASE WHEN lower(coalesce(payload->>'type','')) IN ('pwd','password') THEN NULL ELSE payload->'value' END)
 FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'=$1
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
 ORDER BY sequence LIMIT 1001`, id, app)
	if err != nil {
		return nil, err
	}
	configs, err := contract.ReadDocuments(rows, "paramsId")
	if err != nil {
		return nil, err
	}
	if len(configs) > 1000 {
		return nil, contract.ModelError("默认配置标签参数数量超过限制")
	}
	keys := make(map[string]bool, len(configs))
	for _, param := range configs {
		key := param.String("key")
		if key == "" || keys[key] {
			return nil, contract.ModelError("默认配置参数键为空或重复")
		}
		keys[key] = true
		switch strings.ToLower(param.String("type")) {
		case "pwd", "password":
			param["type"], param["redacted"] = "pwd", true
			delete(param, "value")
		case "string", "json", "hosts":
		default:
			return nil, contract.ModelError("默认配置参数类型无效")
		}
	}
	label["configs"] = configs
	data, err := json.Marshal(label)
	if err != nil {
		return nil, err
	}
	if len(data) > 16<<20 {
		return nil, contract.ModelError("默认配置超过仓库 JSON 文件大小限制")
	}
	return data, nil
}
