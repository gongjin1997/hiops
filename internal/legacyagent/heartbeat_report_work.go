package legacyagent

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/lib/pq"
)

// This table and both referenced audit rows live in the environment schema.
// Keep the recorded identity when the operator later deletes a directory row.
const CMDBReportSchema = `CREATE TABLE liveops_agent_cmdb_report (
 log_id integer PRIMARY KEY REFERENCES ap_operate_log_t(id),
 refresh_id integer NOT NULL REFERENCES ap_operate_log_t(id),
 environment_id text NOT NULL, app_id text NOT NULL, agent_id integer NOT NULL,
 actor text NOT NULL, binding text NOT NULL, host_name text NOT NULL, host_ip text NOT NULL,
 state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','sending','accepted','acknowledged','rejected','unknown','not-sent')),
 due timestamptz NOT NULL DEFAULT clock_timestamp(), permission_checks smallint NOT NULL DEFAULT 0 CHECK (permission_checks BETWEEN 0 AND 5), attempt uuid, http_status smallint CHECK (http_status BETWEEN 100 AND 599),
 UNIQUE(refresh_id,agent_id),
 CHECK ((state='queued' AND attempt IS NULL AND http_status IS NULL) OR
 (state='sending' AND attempt IS NOT NULL AND http_status IS NULL) OR state='not-sent' OR
 (state IN ('accepted','acknowledged','rejected','unknown') AND attempt IS NOT NULL))
);
CREATE INDEX liveops_agent_cmdb_report_queued ON liveops_agent_cmdb_report(environment_id,app_id,binding,due,log_id) WHERE state='queued';
CREATE INDEX liveops_agent_cmdb_report_inflight ON liveops_agent_cmdb_report(environment_id,app_id,due,log_id) WHERE state='sending';`

type agentCMDBReport struct {
	logID, agentID, refreshID                 int
	environment, app, actor, binding, attempt string
	host                                      heartbeatHost
}

// HTTPS bindings are hashes. This value identifies the CMDB in the same
// environment database and remains valid across process restarts.
const localCMDBReportBinding = "local-cmdb"

func queueNewAgentReports(r *http.Request, tx *sql.Tx, refreshID int64, binding string, agents []int) error {
	// Take identities from the directory rows just inserted, in insertion
	// order. The existing protected log marker also works with v79 web clients.
	res, err := tx.ExecContext(r.Context(), `WITH logs AS (
 INSERT INTO ap_operate_log_t(app_id,target_type,target_id,operate_type,operate_result,operate_log,
 host_name,host_ip,created_by,created_date)
 SELECT a.app_id,'agent',a.id,'reportHost','queued',$3,a.host_name,a.host_ip,a.created_by,clock_timestamp()
 FROM ap_agent_t a WHERE a.app_id=$1 AND a.id=ANY($2::integer[]) AND a.created_by=$4 ORDER BY a.id
 RETURNING id,target_id,host_name,host_ip,created_by)
 INSERT INTO liveops_agent_cmdb_report(log_id,refresh_id,environment_id,app_id,agent_id,actor,binding,host_name,host_ip)
 SELECT id,$5,$6,$1,target_id,created_by,$7,host_name,host_ip FROM logs`,
		app(r), pq.Array(agents), heartbeatDiscovery, actor(r), refreshID, r.PathValue("project"), binding)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != int64(len(agents)) {
		return errors.New("CMDB 上报与新增节点的归属不一致")
	}
	return err
}

type AuthorizeAgentReport func(context.Context, *sql.Tx, string) (bool, error)
type ReceiveAgentReport func(ctx context.Context, tx *sql.Tx, environment, app, actor, name, address string) (bool, error)

// DeliverAgentReport processes one environment-owned intent. A committed
// transport handoff is never selected for another modifying request.
func DeliverAgentReport(ctx context.Context, db *sql.DB, environment, app string, provider *HeartbeatProvider, authorize AuthorizeAgentReport, receive ReceiveAgentReport) (bool, error) {
	if environment == "" || app == "" || authorize == nil {
		return false, errors.New("CMDB 上报缺少环境、应用或操作权限检查")
	}
	netCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	tx, err := db.BeginTx(netCtx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	item := agentCMDBReport{environment: environment, app: app}
	// Resolve abandoned handoffs even if the target registration was removed.
	// Pick each head through its own partial index. Jobs for a different
	// target stay untouched; restoring their registration makes them eligible.
	err = tx.QueryRowContext(netCtx, `SELECT log_id,actor FROM liveops_agent_cmdb_report
 WHERE environment_id=$1 AND app_id=$2 AND state='sending' AND due<=statement_timestamp()
 ORDER BY due,log_id LIMIT 1 FOR UPDATE SKIP LOCKED`, environment, app).Scan(&item.logID, &item.actor)
	if err == nil {
		return true, item.settle(netCtx, tx, "unknown", "unknown", 0)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var bindings []string
	if binding, ok := provider.AgentReportBinding(environment, app); ok {
		bindings = append(bindings, binding)
	}
	if receive != nil {
		bindings = append(bindings, localCMDBReportBinding)
	}
	if len(bindings) == 0 {
		return false, nil
	}
	err = tx.QueryRowContext(netCtx, `SELECT log_id,agent_id,refresh_id,actor,binding,host_name,host_ip
 FROM liveops_agent_cmdb_report WHERE environment_id=$1 AND app_id=$2 AND binding=ANY($3::text[]) AND state='queued' AND due<=statement_timestamp()
 ORDER BY due,log_id LIMIT 1 FOR UPDATE SKIP LOCKED`, environment, app, pq.Array(bindings)).
		Scan(&item.logID, &item.agentID, &item.refreshID, &item.actor, &item.binding, &item.host.Name, &item.host.IP)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	allowed, err := authorize(netCtx, tx, item.actor)
	if err != nil {
		return false, err
	}
	if !allowed {
		return true, item.waitForPermission(netCtx, tx)
	}
	var exists bool
	err = tx.QueryRowContext(netCtx, `SELECT true FROM ap_agent_t a JOIN ap_operate_log_t source
 ON source.id=$5 AND source.app_id=a.app_id AND source.target_type='agent' AND source.operate_type='refresh'
 AND source.operate_result IN ('completed','partial') AND source.operate_log=$6 AND source.created_by=$7
 WHERE a.app_id=$1 AND a.id=$2 AND a.host_name=$3 AND a.host_ip=$4 AND a.created_by=$7 FOR SHARE OF a,source`,
		app, item.agentID, item.host.Name, item.host.IP, item.refreshID, heartbeatDiscovery, item.actor).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return true, item.settle(netCtx, tx, "not-sent", "source-changed", 0)
	}
	if err != nil {
		return false, err
	}
	if item.binding == localCMDBReportBinding {
		accepted, err := receive(netCtx, tx, environment, app, item.actor, item.host.Name, item.host.IP)
		if err != nil {
			return false, err
		}
		state := string(HeartbeatReportRejected)
		if accepted {
			state = string(HeartbeatReportAccepted)
		}
		return true, item.settle(netCtx, tx, state, state, 0)
	}
	err = tx.QueryRowContext(netCtx, `UPDATE liveops_agent_cmdb_report SET state='sending',attempt=gen_random_uuid(),
 due=clock_timestamp()+interval '45 seconds' WHERE log_id=$1 RETURNING attempt::text`, item.logID).Scan(&item.attempt)
	if err != nil {
		return false, err
	}
	if err = item.updateAudit(netCtx, tx, "dispatched"); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}

	out := provider.reportNewAgent(netCtx, environment, app, item.binding, item.actor, item.host)
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	retryUnsent := netCtx.Err() != nil && out.Outcome == HeartbeatReportNotSent
	for {
		err := item.finish(persist, db, out, retryUnsent)
		var pg *pq.Error
		if !errors.As(err, &pg) || (pg.Code != "40001" && pg.Code != "40P01") {
			return true, err
		}
		// Only the local receipt transaction is repeated. Reuse the same
		// attempt even if another worker has already marked it unknown.
		select {
		case <-persist.Done():
			return true, persist.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (item agentCMDBReport) updateAudit(ctx context.Context, tx *sql.Tx, state string) error {
	res, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$3,last_updated_date=clock_timestamp(),last_updated_by=$4
 WHERE id=$1 AND app_id=$2 AND operate_type='reportHost' AND operate_log=$5`, item.logID, item.app, state, item.actor, heartbeatDiscovery)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("CMDB 上报与原操作回执不匹配")
	}
	return err
}

func (item agentCMDBReport) waitForPermission(ctx context.Context, tx *sql.Tx) error {
	var first bool
	err := tx.QueryRowContext(ctx, `UPDATE liveops_agent_cmdb_report
 SET due=clock_timestamp()+make_interval(secs=>3*(1<<permission_checks::int)),permission_checks=least(permission_checks+1,5)
 WHERE log_id=$1 RETURNING permission_checks=1`, item.logID).Scan(&first)
	if err != nil {
		return err
	}
	if first {
		if err := item.updateAudit(ctx, tx, "waiting-permission"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (item agentCMDBReport) settle(ctx context.Context, tx *sql.Tx, state, auditState string, httpStatus int) error {
	if _, err := tx.ExecContext(ctx, `UPDATE liveops_agent_cmdb_report SET state=$2,http_status=nullif($3::smallint,0),
 attempt=CASE WHEN binding=$4 AND $2 IN ('accepted','rejected') THEN gen_random_uuid() ELSE attempt END WHERE log_id=$1`,
		item.logID, state, httpStatus, localCMDBReportBinding); err != nil {
		return err
	}
	if err := item.updateAudit(ctx, tx, auditState); err != nil {
		return err
	}
	return tx.Commit()
}

func (item agentCMDBReport) finish(ctx context.Context, db *sql.DB, out HeartbeatReportReceipt, retryUnsent bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM liveops_agent_cmdb_report
 WHERE log_id=$1 AND environment_id=$2 AND app_id=$3 AND binding=$4 AND attempt=$5::uuid FOR UPDATE`,
		item.logID, item.environment, item.app, item.binding, item.attempt).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state != "sending" && state != "unknown" {
		return nil
	}
	if retryUnsent && out.Outcome == HeartbeatReportNotSent {
		// Only the originating attempt can establish that transport was
		// never entered. Connection or response errors remain uncertain.
		_, err = tx.ExecContext(ctx, `UPDATE liveops_agent_cmdb_report SET state='queued',attempt=NULL,http_status=NULL,permission_checks=0,due=clock_timestamp() WHERE log_id=$1`, item.logID)
		if err != nil {
			return err
		}
		if err = item.updateAudit(ctx, tx, "queued"); err != nil {
			return err
		}
		return tx.Commit()
	}
	return item.settle(ctx, tx, string(out.Outcome), string(out.Outcome), out.HTTPStatus)
}

// Attach only stable receipts for already-authorized rows of the current page.
func (s Service) attachCMDBReportReceipts(r *http.Request, data []doc) error {
	var ids []int
	byID := make(map[int]doc)
	for _, row := range data {
		if row["operateType"] == "reportHost" && row["operateLog"] == heartbeatDiscovery {
			id := num(row["operateLogId"])
			ids = append(ids, id)
			byID[id] = row
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT q.log_id,q.refresh_id,q.http_status,l.operate_result,q.binding,q.state
 FROM liveops_agent_cmdb_report q JOIN ap_operate_log_t l ON l.id=q.log_id AND l.app_id=q.app_id
 WHERE q.environment_id=$1 AND q.app_id=$2 AND q.log_id=ANY($3::int[])`, r.PathValue("project"), app(r), pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	binding, configured := s.heartbeats.AgentReportBinding(r.PathValue("project"), app(r))
	for rows.Next() {
		var id, refresh int
		var status sql.NullInt64
		var state, recordBinding, workState string
		if err := rows.Scan(&id, &refresh, &status, &state, &recordBinding, &workState); err != nil {
			return err
		}
		if workState == "queued" && recordBinding != localCMDBReportBinding && (!configured || recordBinding != binding) {
			state = "waiting-target"
		}
		row := byID[id]
		row["refreshId"], row["operateResult"] = refresh, state
		if status.Valid {
			row["reportHttpStatus"] = status.Int64
		}
	}
	return rows.Err()
}
