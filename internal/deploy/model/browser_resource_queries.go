package model

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/deploy/contract"
)

func (s Service) RegisterResourceQueries(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.MetaSourcePrefix+"/queryMetaSrcByType", access(s.Handle(s.queryAppMetadata)))
}

func (s Service) queryAppMetadata(r *http.Request, in contract.Document) (contract.Reply, error) {
	app, parent := contract.AppID(r), in.String("parentId")
	if app == "" {
		return contract.Reply{}, contract.ModelError("修改元数据项appid不能为空")
	}
	if strings.TrimSpace(parent) == "" {
		return contract.Reply{}, contract.ModelError("修改元数据项parentId不能为空")
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	rows, err := readMetadataChildren(ctx, tx, app, parent, in.String("sourceType"), in.String("sourceName"), in.String("sourceVal"))
	if err != nil {
		return contract.Reply{}, err
	}
	data, err := scopedMetadataTree(ctx, tx, app, rows, strings.EqualFold(in.String("queryAllFlage"), "true"), map[string]bool{parent: true}, new(int))
	if err != nil {
		return contract.Reply{}, err
	}
	return contract.Reply{Code: "200", Data: data}, tx.Commit()
}

func readMetadataChildren(ctx context.Context, tx *sql.Tx, app, parent, kind, name, source string) ([]contract.Document, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM config_master_data
WHERE payload->>'sourceParentId'=$2
  AND (payload->>'appId'=$1 OR lower(coalesce(payload->>'isShare','')) IN ('y','true'))
  AND ($3='' OR payload->>'sourceType'=$3)
  AND ($4='' OR payload->>'sourceName'=$4)
  AND ($5='' OR payload#>>'{sourceObj,data}'=$5)
ORDER BY payload->>'createDate' DESC NULLS LAST,sequence DESC
LIMIT 10001`, app, parent, kind, name, source)
	if err != nil {
		return nil, err
	}
	docs, err := contract.ReadDocuments(rows, "sourceId")
	if err != nil {
		return nil, err
	}
	return docs, rows.Err()
}

func scopedMetadataTree(ctx context.Context, tx *sql.Tx, app string, rows []contract.Document, recursive bool, ancestors map[string]bool, visited *int) (contract.Document, error) {
	tree := contract.Document{}
	for _, row := range rows {
		id := row.String("sourceId")
		if id == "" || ancestors[id] || len(ancestors) > 30 || *visited >= 10000 {
			return nil, contract.ModelError("元数据目录包含循环或超过查询限制")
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
				return nil, contract.ModelError("元数据目录超过查询限制")
			}
			row["childs"] = children
		}
		tree[id] = row
	}
	return tree, nil
}
