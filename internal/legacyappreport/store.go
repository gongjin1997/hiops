package legacyappreport

import (
	"database/sql"
	"errors"
	"net/http"
)

type store struct{ db *sql.DB }

type modelCounts struct {
	Total  int `json:"total"`
	AuthMy int `json:"authMy"`
	My     int `json:"my"`
}

type jobCounts struct {
	Total   int `json:"total"`
	Success int `json:"success"`
	Fail    int `json:"fail"`
	Other   int `json:"other"`
}

type deployReport struct {
	MyAppReport     modelCounts `json:"myAppReport"`
	MyClusterReport modelCounts `json:"myClusterReport"`
	MyJobReport     jobCounts   `json:"myJobReport"`
}

// App and cluster windows are global. Ownership and sharing are determined
// within each window. Jobs are application-scoped before taking their window;
// the original service filters out child jobs after the DAO returns it.
const deployReportQuery = `
WITH models AS (
 SELECT kind,
  coalesce(lower(payload->>'appId') = lower($1), false) AS local,
  coalesce(lower(payload->>'createBy') = lower($2), false) AS authored,
  coalesce(lower(payload->>'share') = 'y', false) AS shared
 FROM (VALUES ('app'), ('cluster')) AS expected(kind)
 CROSS JOIN LATERAL (
  SELECT payload FROM liveops_deployment_doc
  WHERE family = 'dp_appmodel_t' AND payload->>'amType' = expected.kind
  ORDER BY (payload->>'lasteUpadteDate') COLLATE "C" DESC NULLS LAST, seq
  LIMIT 9999
 ) AS selected
), model_counts AS (
 SELECT
  count(*) FILTER (WHERE kind = 'app') AS app_total,
  count(*) FILTER (WHERE kind = 'app' AND (local OR shared) AND NOT (local AND authored)) AS app_auth,
  count(*) FILTER (WHERE kind = 'app' AND local AND authored) AS app_mine,
  count(*) FILTER (WHERE kind = 'cluster') AS cluster_total,
  count(*) FILTER (WHERE kind = 'cluster' AND (local OR shared) AND NOT (local AND authored)) AS cluster_auth,
  count(*) FILTER (WHERE kind = 'cluster' AND local AND authored) AS cluster_mine
 FROM models
), job_window AS (
 SELECT payload FROM liveops_deployment_doc
 WHERE family = 'dp_appmodel_job_t' AND payload->>'appId' = $1
 ORDER BY (payload->>'createDate') COLLATE "C" DESC NULLS LAST, seq
 LIMIT 9999
), job_counts AS (
 SELECT count(*) AS total,
  count(*) FILTER (WHERE lower(payload->>'status') = 'success') AS success,
  count(*) FILTER (WHERE lower(payload->>'status') = 'fail') AS fail
 FROM job_window WHERE coalesce(payload->>'parentId', '') = ''
)
SELECT app_total, app_auth, app_mine, cluster_total, cluster_auth, cluster_mine,
 total, success, fail, total - success - fail
FROM model_counts CROSS JOIN job_counts`

func (s store) deployReport(r *http.Request, app, actor string) (any, error) {
	var data deployReport
	a, c, j := &data.MyAppReport, &data.MyClusterReport, &data.MyJobReport
	err := s.db.QueryRowContext(r.Context(), deployReportQuery, app, actor).Scan(
		&a.Total, &a.AuthMy, &a.My, &c.Total, &c.AuthMy, &c.My,
		&j.Total, &j.Success, &j.Fail, &j.Other,
	)
	return data, err
}

type resourceModelCounts struct {
	AllModels      int `json:"allModels"`
	AppIDModels    int `json:"appIdModels"`
	MyCreateModels int `json:"myCreateModels"`
}

type resourceLogCounts struct {
	All     int `json:"all"`
	Success int `json:"success"`
	Fail    int `json:"fail"`
	Stop    int `json:"stop"`
	Other   int `json:"other"`
}

type resourceReport struct {
	OpenSerModelReport resourceModelCounts `json:"openSerModelReport"`
	OpenSerLogsReport  resourceLogCounts   `json:"openSerLogsReport"`
}

var errIncompleteResourceModel = errors.New("missing resource model identity")

// The resource model lookup uses exact equality. The stack DAO leaves the
// client query builder's default first page of 10 hits in place.
const resourceReportQuery = `
WITH models AS (
 SELECT payload FROM liveops_deployment_doc WHERE family = 'op_service_model_t'
 ORDER BY (payload->>'createTime') COLLATE "C" DESC NULLS LAST, seq
 LIMIT 9999
), model_counts AS (
 SELECT count(*) AS total,
  count(*) FILTER (WHERE payload->>'appId' = $1) AS local,
  count(*) FILTER (WHERE payload->>'appId' = $1 AND payload->>'createBy' = $2) AS authored,
  count(*) FILTER (WHERE payload->>'appId' IS NULL OR (payload->>'appId' = $1 AND payload->>'createBy' IS NULL)) AS incomplete
 FROM models
), log_window AS (
 SELECT payload FROM liveops_deployment_doc
 WHERE family = 'op_service_t' AND payload->>'appId' = $1
 ORDER BY (payload->>'createTime') COLLATE "C" DESC NULLS LAST, seq
 LIMIT 10
), log_counts AS (
 SELECT count(*) AS total,
  count(*) FILTER (WHERE payload->>'status' = 'success') AS success,
  count(*) FILTER (WHERE payload->>'status' IN ('fail', 'timeout')) AS fail,
  count(*) FILTER (WHERE payload->>'status' = 'stop') AS stop
 FROM log_window
)
SELECT m.total, m.local, m.authored, m.incomplete,
 l.total, l.success, l.fail, l.stop, l.total - l.success - l.fail - l.stop
FROM model_counts m CROSS JOIN log_counts l`

func (s store) resourceReport(r *http.Request, app, actor string) (any, error) {
	var data resourceReport
	var incomplete int
	m, l := &data.OpenSerModelReport, &data.OpenSerLogsReport
	err := s.db.QueryRowContext(r.Context(), resourceReportQuery, app, actor).Scan(
		&m.AllModels, &m.AppIDModels, &m.MyCreateModels, &incomplete,
		&l.All, &l.Success, &l.Fail, &l.Stop, &l.Other,
	)
	if err == nil && incomplete > 0 {
		err = errIncompleteResourceModel
	}
	return data, err
}
