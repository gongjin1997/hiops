package legacyappmodel

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

const MetaSourcePrefix = ServicePrefix + "/metasource"
const legacyOrderFamily = "op_subscription_t"

func (s service) registerResourceQueries(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+MetaSourcePrefix+"/queryMetaSrcByType", access(s.handle(s.queryAppMetadata)))
	m.Handle("POST "+MetaSourcePrefix+"/queryOpSubs", access(s.handle(s.queryLegacyOrders)))
	m.Handle("POST "+MetaSourcePrefix+"/createSubService", access(s.handle(s.createLegacyOrder)))
}

func (s service) queryAppMetadata(r *http.Request, in document) (reply, error) {
	app, parent := appID(r), in.string("parentId")
	if app == "" {
		return reply{}, modelError("修改元数据项appid不能为空")
	}
	if strings.TrimSpace(parent) == "" {
		return reply{}, modelError("修改元数据项parentId不能为空")
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	rows, err := readMetadataChildren(ctx, tx, app, parent, in.string("sourceType"), in.string("sourceName"), in.string("sourceVal"))
	if err != nil {
		return reply{}, err
	}
	data, err := scopedMetadataTree(ctx, tx, app, rows, strings.EqualFold(in.string("queryAllFlage"), "true"), map[string]bool{parent: true}, new(int))
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: data}, tx.Commit()
}

func readMetadataChildren(ctx context.Context, tx *sql.Tx, app, parent, kind, name, source string) ([]document, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM legacy_config_center_docs
WHERE kind='dp_metaresource_t' AND payload->>'sourceParentId'=$2
  AND (payload->>'appId'=$1 OR lower(coalesce(payload->>'isShare','')) IN ('y','true'))
  AND ($3='' OR payload->>'sourceType'=$3)
  AND ($4='' OR payload->>'sourceName'=$4)
  AND ($5='' OR payload#>>'{sourceObj,data}'=$5)
ORDER BY payload->>'createDate' DESC NULLS LAST,sequence DESC
LIMIT 10001`, app, parent, kind, name, source)
	if err != nil {
		return nil, err
	}
	return readDocuments(rows, "sourceId")
}

func scopedMetadataTree(ctx context.Context, tx *sql.Tx, app string, rows []document, recursive bool, ancestors map[string]bool, visited *int) (document, error) {
	tree := document{}
	for _, row := range rows {
		id := row.string("sourceId")
		if id == "" || ancestors[id] || len(ancestors) > 30 || *visited >= 10000 {
			return nil, modelError("元数据目录包含循环或超过查询限制")
		}
		*visited = *visited + 1
		children, err := readMetadataChildren(ctx, tx, app, id, "", "", "")
		if err != nil {
			return nil, err
		}
		if recursive {
			ancestors[id] = true
			row["childs"], err = scopedMetadataTree(ctx, tx, app, children, true, ancestors, visited)
			delete(ancestors, id)
			if err != nil {
				return nil, err
			}
		} else {
			*visited += len(children)
			if *visited > 10000 {
				return nil, modelError("元数据目录超过查询限制")
			}
			row["childs"] = children
		}
		tree[id] = row
	}
	return tree, nil
}

func (s service) queryLegacyOrders(r *http.Request, in document) (reply, error) {
	page, size, err := listDefaults(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	const where = ` FROM liveops_deployment_doc
WHERE family=$1 AND coalesce(nullif(payload->>'appId',''), payload->>'serviceProjectId')=$2
  AND ($3='' OR payload->>'subId'=$3)
  AND ($4='' OR payload->>'orderId'=$4)`
	args := []any{legacyOrderFamily, appID(r), in.string("subId"), in.string("orderId")}
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return reply{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, payload - ARRAY['secret','securityCode','security_code','privateAttrs','private_attrs','token']::text[]`+
		where+" ORDER BY payload->>'createTime' DESC NULLS LAST, seq DESC LIMIT $5 OFFSET $6", append(args, size, (page-1)*size)...)
	if err != nil {
		return reply{}, err
	}
	orders, err := readDocuments(rows, "dataId")
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: orders, Total: &total}, tx.Commit()
}
