package legacyappmodel

import (
	"database/sql"
	"net/http"
)

const OpenServicePrefix = ServicePrefix + "/openservice"
const openServiceFamily = "op_service_model_t"

func (s service) registerOpenServiceQueries(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+OpenServicePrefix+"/queryOpenServer", access(s.handle(s.queryOpenServiceModels)))
	mux.Handle("POST "+OpenServicePrefix+"/queryServerName", access(s.handle(s.queryOpenServiceNames)))
	mux.Handle("POST "+OpenServicePrefix+"/addOpenServer", access(s.handle(s.saveOpenService)))
	mux.Handle("POST "+OpenServicePrefix+"/delOpenServer", access(s.handle(s.deleteOpenService)))
}

func (s service) queryOpenServiceModels(r *http.Request, in document) (reply, error) {
	return s.openServiceQuery(r, in, false)
}

func (s service) queryOpenServiceNames(r *http.Request, in document) (reply, error) {
	return s.openServiceQuery(r, in, true)
}

func (s service) openServiceQuery(r *http.Request, in document, namesOnly bool) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	const where = ` FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND ($3='' OR id=$3) AND ($4='' OR strpos(payload->>'serverName',$4)>0)
 AND ($5='' OR payload->>'serverCode'=$5) AND ($6='' OR payload->>'appModelID'=$6)`
	args := []any{openServiceFamily, appID(r), fieldAlias(in, "modeId", "id"), in.string("serverName"), in.string("serverCode"), in.string("appModelID")}
	out := reply{Code: "200"}
	query := "SELECT id,payload" + where + " ORDER BY payload->>'serverName',seq DESC"
	if page > 0 {
		var total int
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
			return reply{}, err
		}
		out.Total = &total
		query += " LIMIT $7 OFFSET $8"
		args = append(args, size, (page-1)*size)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return reply{}, err
	}
	data, err := readDocuments(rows, "modeId")
	if err != nil {
		return reply{}, err
	}
	for i, row := range data {
		public := document{"modeId": row["modeId"], "serverCode": row["serverCode"], "serverName": row["serverName"]}
		if !namesOnly {
			for _, key := range []string{"appId", "appModelID", "configID", "createBy", "createTime", "createDate", "lastUpdateBy", "lastUpdateTime", "lasteUpdateBy", "lasteUpadteDate"} {
				if value, ok := row[key]; ok {
					public[key] = value
				}
			}
			public["machineInfo"] = publicOpenServiceProfile(objectField(row, "machineInfo"))
			accounts := make([]document, 0)
			for _, account := range row.objects("accountInfo") {
				accounts = append(accounts, publicOpenServiceProfile(account))
			}
			public["accountInfo"] = accounts
		}
		data[i] = public
	}
	out.Data = data
	return out, tx.Commit()
}

func publicOpenServiceProfile(raw document) document {
	if raw == nil {
		return nil
	}
	out := document{}
	for _, key := range []string{
		"id", "name", "type", "account", "accountName", "enterprise", "enterpriseId", "enterpriseName", "project", "projectId", "projectName",
		"region", "regionName", "azone", "azName", "availabilityZone", "securityArea", "securityAreaName", "flavor", "flavorName", "flavorType",
		"templateName", "imageId", "imageName", "number", "machineNum", "availability_zone", "alias", "hostType",
	} {
		if value, exists := raw[key]; exists {
			out[key] = value
		}
	}
	return out
}
