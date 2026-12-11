package engineering

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

const engineeringTemplateQueueSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `engineering_template_work (
 project text NOT NULL REFERENCES legacy_deploy_progress(id) ON DELETE CASCADE,
 operation text NOT NULL CHECK(operation IN ('import','validate')),
 entry_key text NOT NULL, signature text NOT NULL, requested jsonb NOT NULL, actor text NOT NULL,
 state text NOT NULL CHECK(state IN ('queued','running','done','unknown')),
 lease text, expires timestamptz, result jsonb, created timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project,operation,entry_key));
CREATE INDEX ` + store.LegacyTablePrefix + `engineering_template_due ON ` + store.LegacyTablePrefix + `engineering_template_work(state,expires,created);`

//go:embed template_queue_indexes.sql
var engineeringTemplateQueueIndexesSchema string

type templateProgress struct{ preparation, stage httpx.PortalInput }

var errTemplateProgressMissing = ops.BasicInvalid("工程没有准备进度记录")

func readTemplateProgress(ctx context.Context, tx *sql.Tx, project string) (templateProgress, error) {
	var p templateProgress
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT coalesce(nullif(deploy_preparation,''),'{}') FROM delivery_project_progresses WHERE id=$1 FOR UPDATE", project).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errTemplateProgressMissing
	}
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal([]byte(raw), &p.preparation); err != nil {
		return p, err
	}
	if p.preparation == nil {
		p.preparation = httpx.PortalInput{}
	}
	p.stage = mapField(p.preparation, "8")
	if p.stage == nil {
		p.stage = httpx.PortalInput{}
		p.preparation["8"] = p.stage
	}
	return p, nil
}

func (p templateProgress) save(ctx context.Context, tx *sql.Tx, project, actor string) error {
	raw, err := json.Marshal(p.preparation)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE delivery_project_progresses SET deploy_preparation=$2,last_updated_by=$3,last_updated_time=clock_timestamp() WHERE id=$1", project, string(raw), actor)
	return err
}

func requestedTemplateKey(row httpx.PortalInput) (string, error) {
	switch strings.ToLower(httpx.PortalText(row, "deployType")) {
	case "appdeploy":
		id, kind := httpx.PortalText(row, "id"), httpx.PortalText(row, "templateType")
		if release.ValidReleaseText(id, 128) && (kind == "model" || kind == "groupModel") {
			return kind + "/" + id, nil
		}
	case "iac":
		return "", ops.BasicInvalid("已停用外部 IaC 模板，仅支持平台原生模板")
	}
	return "", ops.BasicInvalid("模板类型、编号或文件路径无效")
}

func templateRows(p templateProgress) []httpx.PortalInput {
	raw, _ := p.stage["templateList"].([]any)
	rows := make([]httpx.PortalInput, 0, len(raw))
	for _, v := range raw {
		if row, ok := v.(map[string]any); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

func (s *Service) submitTemplateImport(w http.ResponseWriter, r *http.Request) {
	var input []httpx.PortalInput
	if !readEngineeringTemplateList(w, r, &input) {
		return
	}
	if len(input) == 0 || len(input) > 1024 {
		templateReply(w, r, nil, "", ops.BasicInvalid("请选择一至 1024 个模板"))
		return
	}
	project, err := s.TemplateProject(r.Context(), r.URL.Query().Get("projectId"))
	if err != nil {
		templateReply(w, r, nil, "", err)
		return
	}
	count, err := s.queueEngineeringTemplateImports(r.Context(), project, r.Header.Get("userid"), input)
	templateReply(w, r, fmt.Sprintf("异步导入%d个模板，请循环查看导入进度", count), "SUCCESS", err)
}

func (s *Service) queueEngineeringTemplateImports(ctx context.Context, project engineeringProjectTemplate, actor string, requested []httpx.PortalInput) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	progress, err := readTemplateProgress(ctx, tx, project.id)
	if err != nil {
		return 0, err
	}
	previous := map[string]httpx.PortalInput{}
	priorRows := templateRows(progress)
	for _, row := range priorRows {
		if key, e := requestedTemplateKey(row); e == nil {
			previous[key] = row
		}
	}
	result := make([]httpx.PortalInput, 0, len(requested))
	seen := map[string]bool{}
	count := 0
	for _, row := range requested {
		key, err := requestedTemplateKey(row)
		if err != nil {
			return 0, err
		}
		if seen[key] {
			return 0, ops.BasicInvalid("选择的模板重复")
		}
		seen[key] = true
		if app := httpx.PortalText(row, "appid"); app != "" && strings.EqualFold(httpx.PortalText(row, "deployType"), "appDeploy") && app != s.LegacyAppID() {
			return 0, ops.BasicInvalid("模板不属于当前应用")
		}
		status := httpx.PortalText(row, "status")
		if old := previous[key]; old != nil && status != "" && !strings.EqualFold(status, "noImport") {
			result = append(result, old)
			continue
		}
		// An original selection ID changes when the picker reopens. Repeating the
		// same submission after a lost response must retain its existing receipt.
		sign := release.ReleaseHash([]byte(project.version + "\x00" + key + "\x00" + httpx.PortalText(row, "id") + "\x00" + httpx.PortalText(row, "version")))
		raw, err := json.Marshal(row)
		if err != nil {
			return 0, err
		}
		state, receipt, added, err := enqueueEngineeringTemplateImport(ctx, tx, project.id, key, sign, actor, raw)
		if err != nil {
			return 0, err
		}
		if added {
			count++
		}
		if state == "done" || state == "unknown" {
			row = receipt
		} else {
			row["status"] = "inImport"
			delete(row, "message")
		}
		result = append(result, row)
	}
	for _, old := range priorRows {
		key, err := requestedTemplateKey(old)
		if err == nil && !seen[key] && httpx.PortalText(old, "status") == "inImport" {
			result = append(result, old)
		}
	}
	progress.stage["templateList"] = result
	if err = progress.save(ctx, tx, project.id, actor); err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func enqueueEngineeringTemplateImport(ctx context.Context, tx *sql.Tx, project, key, sign, actor string, raw []byte) (string, httpx.PortalInput, bool, error) {
	var state, old string
	var receipt []byte
	err := tx.QueryRowContext(ctx, "SELECT state,signature,result FROM delivery_template_works WHERE project=$1 AND operation='import' AND entry_key=$2 FOR UPDATE", project, key).Scan(&state, &old, &receipt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, err
	}
	if err == nil {
		var data httpx.PortalInput
		if len(receipt) > 0 {
			if err = json.Unmarshal(receipt, &data); err != nil {
				return "", nil, false, err
			}
		}
		if state == "queued" || state == "running" || sign == old && (state == "unknown" || state == "done" && httpx.PortalText(data, "status") != "fail") {
			return state, data, false, nil
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_template_works(project,operation,entry_key,signature,requested,actor,state) VALUES($1,'import',$2,$3,$4,$5,'queued')
 ON CONFLICT(project,operation,entry_key) DO UPDATE SET signature=excluded.signature,requested=excluded.requested,actor=excluded.actor,state='queued',result=NULL,lease=NULL,expires=NULL,created=clock_timestamp()`, project, key, sign, string(raw), actor)
	return "queued", nil, true, err
}

func (s *Service) submitTemplateValidation(w http.ResponseWriter, r *http.Request) {
	var ids []string
	if !readEngineeringTemplateList(w, r, &ids) {
		return
	}
	if len(ids) > 1024 {
		templateReply(w, r, nil, "", ops.BasicInvalid("模板校验列表超过上限"))
		return
	}
	project, err := s.TemplateProject(r.Context(), r.URL.Query().Get("projectId"))
	if err != nil {
		templateReply(w, r, nil, "", err)
		return
	}
	if len(ids) == 0 {
		err = s.ClearEngineeringTemplateValidation(r.Context(), project, r.Header.Get("userid"))
		templateReply(w, r, "校验清理完成", "SUCCESS", err)
		return
	}
	count, err := s.QueueEngineeringTemplateValidations(r.Context(), project, r.Header.Get("userid"), ids)
	templateReply(w, r, fmt.Sprintf("异步校验%d个模板，请循环查看导入进度", count), "SUCCESS", err)
}

func (s *Service) ClearEngineeringTemplateValidation(ctx context.Context, project engineeringProjectTemplate, actor string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	progress, err := readTemplateProgress(ctx, tx, project.id)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM delivery_template_works WHERE project=$1 AND operation='validate'", project.id); err != nil {
		return err
	}
	progress.stage["templateValidate"] = httpx.PortalInput{}
	if err = progress.save(ctx, tx, project.id, actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) QueueEngineeringTemplateValidations(ctx context.Context, project engineeringProjectTemplate, actor string, ids []string) (int, error) {
	// A second submission waiting on the same progress row can lose its MVCC
	// snapshot. Retry the whole acceptance; nothing external has been sent.
	for attempt := 0; ; attempt++ {
		count, err := s.acceptEngineeringValidations(ctx, project.id, actor, ids)
		var pg *pq.Error
		if attempt >= 3 || !errors.As(err, &pg) || pg.Code != "40001" {
			return count, err
		}
	}
}

func (s *Service) acceptEngineeringValidations(ctx context.Context, project, actor string, ids []string) (int, error) {
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	progress, e := readTemplateProgress(ctx, tx, project)
	if e != nil {
		return 0, e
	}
	index := map[string]httpx.PortalInput{}
	for _, row := range templateRows(progress) {
		index[httpx.PortalText(row, "id")] = row
	}
	validate := mapField(progress.stage, "templateValidate")
	if validate == nil {
		validate = httpx.PortalInput{}
		progress.stage["templateValidate"] = validate
	}
	rows, e := tx.QueryContext(ctx, `SELECT entry_key FROM delivery_template_works
 WHERE project=$1 AND operation='validate' AND state IN ('queued','running','snapshot_queued','snapshot_running')
 AND entry_key=ANY($2)`, project, pq.Array(ids))
	if e != nil {
		return 0, e
	}
	seen := make(map[string]bool)
	for rows.Next() {
		var id string
		if e := rows.Scan(&id); e != nil {
			rows.Close()
			return 0, e
		}
		seen[id] = true
	}
	if e := rows.Err(); e != nil {
		rows.Close()
		return 0, e
	}
	if e := rows.Close(); e != nil {
		return 0, e
	}
	var selected []httpx.PortalInput
	for _, id := range ids {
		row := index[id]
		if strings.TrimSpace(id) == "" || row == nil || seen[id] {
			continue
		}
		seen[id] = true
		selected = append(selected, row)
		validate[id] = httpx.PortalInput{"status": "run"}
	}
	if len(selected) == 0 {
		return 0, nil
	}
	if e = s.captureValidationWork(ctx, tx, project, actor, selected); e != nil {
		return 0, e
	}
	if e = progress.save(ctx, tx, project, actor); e != nil {
		return 0, e
	}
	if e = tx.Commit(); e != nil {
		return 0, e
	}
	return len(selected), nil
}

type engineeringTemplateWork struct {
	project, operation, key, actor, lease, signature string
	snapshot                                         []byte
	row                                              httpx.PortalInput
	stale                                            bool
}

// The two heads bound the ordered scan to the oldest eligible work. The
// final scan acquires the row lock and can skip any older locked candidate.
const engineeringTemplateClaimSQL = `WITH oldest AS MATERIALIZED (
 (SELECT created,entry_key FROM delivery_template_works
  WHERE state IN ('queued','snapshot_queued') ORDER BY created,entry_key LIMIT 1)
 UNION ALL
 (SELECT created,entry_key FROM delivery_template_works
  WHERE state IN ('queued','snapshot_queued','running','snapshot_running')
    AND state IN ('running','snapshot_running') AND expires<statement_timestamp()
  ORDER BY created,entry_key LIMIT 1)
 ORDER BY created,entry_key LIMIT 1), next AS (
 SELECT project,operation,entry_key,state FROM delivery_template_works
 WHERE (created,entry_key) >= (SELECT created,entry_key FROM oldest)
   AND state IN ('queued','snapshot_queued','running','snapshot_running')
   AND (state IN ('queued','snapshot_queued') OR (state IN ('running','snapshot_running') AND expires<statement_timestamp()))
 ORDER BY created,entry_key LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE delivery_template_works w SET state=CASE WHEN w.validation_inputs IS NULL THEN 'running' ELSE 'snapshot_running' END,
 lease=$1,expires=clock_timestamp()+interval '4 minutes' FROM next
 WHERE (w.project,w.operation,w.entry_key)=(next.project,next.operation,next.entry_key)
 RETURNING w.project,w.operation,w.entry_key,w.actor,w.requested,w.signature,w.validation_inputs,(next.state IN ('running','snapshot_running'))`

func (s *Service) ProcessEngineeringTemplates(ctx context.Context) (bool, error) {
	var job engineeringTemplateWork
	var data []byte
	job.lease = store.UID()
	e := s.DB.QueryRowContext(ctx, engineeringTemplateClaimSQL, job.lease).
		Scan(&job.project, &job.operation, &job.key, &job.actor, &data, &job.signature, &job.snapshot, &job.stale)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if e = json.Unmarshal(data, &job.row); e != nil {
		return false, e
	}
	step, stop := context.WithTimeout(ctx, 150*time.Second)
	defer stop()
	project, e := s.TemplateProject(step, job.project)
	var out httpx.PortalInput
	state := "done"
	if job.stale && job.operation == "import" {
		out = job.row
		out["status"] = "fail"
		out["message"] = "导入回执中断，请核对实际模板版本后重新选择"
		state = "unknown"
	} else if e == nil {
		var allowed bool
		allowed, e = s.templateWorkerAllowed(step, job.actor, job.operation)
		if e == nil && !allowed {
			e = ops.BasicInvalid("执行账号的环境操作权限已撤销")
		}
		if e == nil {
			if job.operation == "import" {
				out, e = s.importEngineeringTemplate(step, project, job.actor, job.row)
			} else {
				out, e = s.validateQueuedEngineeringTemplate(step, project, job)
			}
		}
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if e != nil {
		if job.operation == "import" {
			out = job.row
			out["status"] = "fail"
		} else {
			out = httpx.PortalInput{"status": "error"}
		}
		out["message"] = templateProblem(e)
		if job.operation == "import" && errors.Is(e, errTemplateImportUnconfirmed) {
			state = "unknown"
			out["outcomeUnknown"] = true
		}
	}
	return s.FinishEngineeringTemplate(ctx, job, state, out)
}

func (s *Service) templateWorkerAllowed(ctx context.Context, actor, operation string) (bool, error) {
	db, env := s.controlDB(), s.LegacyProject()
	var role string
	err := db.QueryRowContext(ctx, `SELECT m.role FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND u.account_status='active'`, env, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	path := engineeringTemplatePrefix + "/validate/async"
	if operation == "import" {
		path = engineeringTemplatePrefix + "/import/" + httpx.LegacyStoreType + "/async"
	}
	return iam.EvaluateBusinessPolicy(ctx, db, env, role, actor, []iam.BusinessRoute{{Method: http.MethodPost, Path: path}}, false)
}

func (s *Service) FinishEngineeringTemplate(ctx context.Context, job engineeringTemplateWork, state string, out httpx.PortalInput) (bool, error) {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	progress, e := readTemplateProgress(ctx, tx, job.project)
	if errors.Is(e, errTemplateProgressMissing) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	raw, e := json.Marshal(out)
	if e != nil {
		return false, e
	}
	res, e := tx.ExecContext(ctx, `UPDATE delivery_template_works SET state=$5,result=$6,lease=NULL,expires=NULL,validation_inputs=NULL
 WHERE project=$1 AND operation=$2 AND entry_key=$3 AND lease=$4 AND state IN ('running','snapshot_running')`, job.project, job.operation, job.key, job.lease, state, string(raw))
	if e != nil {
		return false, e
	}
	n, e := res.RowsAffected()
	if e != nil || n == 0 {
		return false, e
	}
	if job.operation == "import" {
		rows := templateRows(progress)
		for i, row := range rows {
			if key, e := requestedTemplateKey(row); e == nil && key == job.key {
				rows[i] = out
				break
			}
		}
		progress.stage["templateList"] = rows
	} else {
		validate := mapField(progress.stage, "templateValidate")
		if validate == nil {
			validate = httpx.PortalInput{}
			progress.stage["templateValidate"] = validate
		}
		validate[job.key] = out
	}
	if e = progress.save(ctx, tx, job.project, job.actor); e != nil {
		return false, e
	}
	return true, tx.Commit()
}
