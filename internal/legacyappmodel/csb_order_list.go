package legacyappmodel

import (
	"database/sql"
	"net/http"
	"strconv"
)

func (s service) listCSBOrders(w http.ResponseWriter, r *http.Request) {
	page, err := s.csbOrderPage(r)
	if err != nil {
		writeReply(w, errorReply(err))
		return
	}
	writeReply(w, reply{Code: "200", Data: page})
}

func (s service) csbOrderPage(r *http.Request) (document, error) {
	query := r.URL.Query()
	limit := 20
	var before int64
	var err error
	if values, ok := query["limit"]; ok {
		if len(values) != 1 {
			return nil, modelError("分页参数无效")
		}
		limit, err = strconv.Atoi(values[0])
		if err != nil || limit < 1 || limit > 100 {
			return nil, modelError("每页订单数须为 1 至 100")
		}
	}
	if values, ok := query["before"]; ok {
		if len(values) != 1 {
			return nil, modelError("分页参数无效")
		}
		before, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || before < 1 {
			return nil, modelError("订单分页位置无效")
		}
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	actor := r.Header.Get("userid")
	canCreate, err := s.canDeployStack(ctx, tx, actor, CSBOrderPath, false)
	if err != nil {
		return nil, err
	}
	canDeployApplication := false
	if canCreate {
		canDeployApplication, err = s.csbDeployAccess(ctx, tx, actor, false)
		if err != nil {
			return nil, err
		}
	}
	canControl := false
	if canCreate {
		canControl, err = s.canDeployStack(ctx, tx, actor, ResourceStackPrefix+"/modifyStatckStatus", false)
		if err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,id,payload->>'orderId',payload->>'template',payload->>'version',
 payload->>'status',payload->>'providerPhase',payload->>'createTime' FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'executor' IN ($3,$6) AND ($4::bigint=0 OR seq<$4)
 ORDER BY seq DESC LIMIT $5`, resourceOrderFamily, appID(r), nativeCSBExecutor, before, limit+1, csbAppExecutor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []document{}
	cursor := ""
	var last int64
	for rows.Next() {
		var seq int64
		var id, orderID, template, version, status, phase, created string
		if err := rows.Scan(&seq, &id, &orderID, &template, &version, &status, &phase, &created); err != nil {
			return nil, err
		}
		if len(page) == limit {
			cursor = strconv.FormatInt(last, 10)
			break
		}
		last = seq
		page = append(page, document{"id": id, "orderId": orderID, "template": template, "version": version,
			"status": status, "providerPhase": phase, "createTime": created})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	reader := s.provider.csbReader()
	return document{"ownerApp": appID(r), "canDeployApplication": canDeployApplication, "orders": page, "nextCursor": cursor, "canCreate": canCreate, "canControl": canControl,
		"configured": reader != nil && reader.writeScope != ""}, tx.Commit()
}
