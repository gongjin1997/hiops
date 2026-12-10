package runconfig

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

func ReadDeploymentInputs(in contract.Document) (map[string]contract.Document, error) {
	input := map[string]contract.Document{}
	if in["inputParams"] == nil {
		return input, nil
	}
	for _, item := range in.Objects("inputParams") {
		key := item.String("key")
		if key == "" || input[key] != nil {
			return nil, contract.ModelError("部署输入参数键为空或重复")
		}
		input[key] = item
	}
	return input, nil
}

func FindRunForMember(ctx context.Context, tx *sql.Tx, app string, job contract.Document) (contract.Document, error) {
	group := job.String("groupId")
	if group == "" || job.String("parentId") != "" {
		return nil, nil
	}
	var id string
	var raw []byte
	err := tx.QueryRowContext(ctx, `WITH candidates AS (
 SELECT id,payload,id=$3 AS exact FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND (id=$3 OR payload->>'jobName'=$3)
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'groupMembers')='array'
   THEN payload->'groupMembers' ELSE '[]'::jsonb END) AS member
  WHERE member->>'jobId'=$4 OR (coalesce(member->>'jobId','')='' AND $5<>'' AND member->>'jobName'=$5))
), resolved AS (
 SELECT id,payload,exact,count(*) OVER () AS matches FROM candidates
)
SELECT id,payload FROM resolved WHERE exact OR matches=1 ORDER BY exact DESC LIMIT 1`,
		contract.ModelGroupJobFamily, app, group, job.String("jobId"), job.String("jobName")).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run, err := contract.DecodeDocument(raw)
	if err != nil {
		return nil, err
	}
	run["id"] = id
	return run, nil
}

func UpdateRunFromMember(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now string) (contract.Document, error) {
	if !contract.TerminalJob(job.String("status")) || job.String("stopScope") == "scheduler" {
		return nil, nil
	}
	run, err := FindRunForMember(ctx, tx, app, job)
	if err != nil || run == nil || contract.TerminalJob(run.String("status")) {
		return run, err
	}
	if MergeGroupMemberReceipt(run, job, now) {
		ReduceGroupOutcome(run, now)
		return run, contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, run.String("id"), run)
	}
	return run, nil
}

func MergeGroupMemberReceipt(run, job contract.Document, now string) bool {
	var target contract.Document
	for _, member := range run.Objects("groupMembers") {
		if member.String("jobId") != job.String("jobId") && (member.String("jobId") != "" ||
			job.String("jobName") == "" || member.String("jobName") != job.String("jobName")) {
			continue
		}
		if target != nil || member.String("amId") != "" && member.String("amId") != job.String("amId") {
			return false
		}
		target = member
	}
	if target == nil || contract.TerminalJob(target.String("status")) {
		return false
	}
	stamp := contract.FieldAlias(job, "endDate", "endTime")
	if stamp == "" {
		stamp = now
	}
	target["jobId"], target["status"], target["endTime"] = job["jobId"], job["status"], stamp
	return true
}

func ReduceGroupOutcome(run contract.Document, now string) {
	result := "success"
	for _, member := range run.Objects("groupMembers") {
		switch strings.ToLower(member.String("status")) {
		case "fail", "timeout":
			result = "fail"
		case "stop":
			if result == "success" {
				result = "stop"
			}
		case "success":
		default:
			run["status"] = "running"
			delete(run, "endTime")
			delete(run, "endDate")
			return
		}
	}
	run["status"], run["endDate"], run["endTime"] = result, now, now
}

// ControlRun requires every child link to be present in the owned parent's
// task list. Historical group name linkage is accepted only through the
// existing unambiguous membership resolver.
func ControlRun(ctx context.Context, tx *sql.Tx, app string, job contract.Document, forExecution bool) (contract.Document, bool, error) {
	text := job.String("groupId")
	seen := map[string]bool{}
	for job.String("parentId") != "" {
		id := job.String("jobId")
		if seen[id] || len(seen) >= 30 {
			return nil, false, nil
		}
		seen[id] = true
		parent, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, job.String("parentId"), "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if !LinkedControlChild(parent, job) {
			return nil, false, nil
		}
		if forExecution && !contract.TerminalJob(job.String("status")) {
			if contract.TerminalJob(parent.String("status")) || job.String("controlReleasedBy") != parent.String("jobId") {
				return nil, false, nil
			}
		}
		job = parent
	}
	if text == "" {
		return nil, true, nil
	}
	run, err := FindRunForMember(ctx, tx, app, job)
	return run, run != nil, err
}

func LinkedControlChild(parent, child contract.Document) bool {
	return parent.String("jobId") == child.String("parentId") && parent.String("groupId") == child.String("groupId") && HasControlChild(parent, child.String("jobId"))
}

func HasControlChild(parent contract.Document, id string) bool {
	for _, ref := range parent.Objects("taskList") {
		switch strings.ToLower(ref.String("taskType")) {
		case "app", "common":
			if ref.String("taskId") == id {
				return true
			}
		}
	}
	return false
}

func ControlTimedOut(task contract.Document, now time.Time) bool {
	begin, err := time.ParseInLocation(contract.TimeFormat, task.String("startDate"), now.Location())
	if err != nil {
		return false
	}
	timeout, err := strconv.Atoi(task.String("timeOut"))
	if err != nil || timeout == 0 {
		timeout = contract.OriginalControlTimeout
	}
	return timeout > 0 && now.Sub(begin) > time.Duration(timeout)*time.Second
}

func (s Service) OwnedControlJobs(ctx context.Context, tx *sql.Tx, app string, run contract.Document, models []string) ([]*contract.DeploymentJob, error) {
	if len(models) == 0 {
		return nil, nil
	}
	groupIDs := []string{run.String("id")}
	if alias := run.String("jobName"); alias != "" && alias != groupIDs[0] {
		groupIDs = append(groupIDs, alias)
	}
	const query = `SELECT id,payload FROM ` + store.LegacyTablePrefix + `deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'groupId'=ANY($3) AND payload->>'amId'=ANY($4)
 ORDER BY payload->>'createDate' DESC NULLS LAST,seq LIMIT 1001`
	rows, err := tx.QueryContext(ctx, query, contract.ModelJobFamily, app, pq.Array(groupIDs), pq.Array(models))
	if err != nil {
		return nil, err
	}
	jobs, err := contract.ReadDocuments(rows, "jobId")
	if err != nil {
		return nil, err
	}
	if len(jobs) > 1000 {
		return nil, contract.ModelError("等待步骤的来源超过限制")
	}
	listed := map[string]bool{}
	for _, member := range run.Objects("groupMembers") {
		if id := member.String("jobId"); id != "" {
			listed[id] = true
		}
	}
	var sources []*contract.DeploymentJob
	for _, source := range jobs {
		if source.String("parentId") != "" || source.String("groupId") != run.String("id") || !listed[source.String("jobId")] {
			scope, owned, err := ControlRun(ctx, tx, app, source, false)
			if err != nil {
				return nil, err
			}
			if !owned || scope.String("id") != run.String("id") {
				continue
			}
		}
		inputs, _, err := s.ControlInputs(ctx, tx, app, source)
		if err != nil {
			return nil, err
		}
		sources = append(sources, &contract.DeploymentJob{Job: source, Inputs: inputs})
	}
	return sources, nil
}

func FinishControlStep(ctx context.Context, tx *sql.Tx, app, id string, task contract.Document, state, message, kind string, now time.Time) (string, error) {
	stamp := now.Format(contract.TimeFormat)
	if task.String("startDate") == "" || task.String("startDate") == "-" {
		task["startDate"] = stamp
	}
	task["taskId"], task["status"] = id, state
	if contract.TerminalJob(state) {
		task["endDate"] = stamp
	}
	if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
		return "", err
	}
	const previous = `SELECT id,payload FROM ` + store.LegacyTablePrefix + `deployment_doc
 WHERE family=$1 AND payload->>'taskId'=$2 AND coalesce(payload->>'appId',$3)=$3
 ORDER BY seq`
	rows, err := tx.QueryContext(ctx, previous, contract.TaskLogFamily, id, app)
	if err != nil {
		return "", err
	}
	var logs []contract.Document
	for rows.Next() {
		var logID string
		var raw []byte
		if err := rows.Scan(&logID, &raw); err != nil {
			rows.Close()
			return "", err
		}
		logDoc, err := contract.DecodeDocument(raw)
		if err != nil {
			rows.Close()
			return "", err
		}
		logDoc["logId"] = logID
		logs = append(logs, logDoc)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if len(logs) == 0 {
		logs = []contract.Document{{"logId": contract.UUID(), "taskId": id, "taskType": task["taskType"], "appId": app, "hostName": "local", "startDate": stamp}}
	}
	for _, logDoc := range logs {
		if logDoc.String("status") == "success" || logDoc["ecsNodeLog"] == true {
			continue
		}
		entries := logDoc.Objects("execResult")
		if n := len(entries); n == 0 || entries[n-1].String("message") != message || logDoc.String("status") != state {
			entries = append(entries, contract.Document{"time": stamp, "message": message, "msg": message, "status": state, "logType": kind})
		}
		logDoc["execResult"], logDoc["status"] = entries, state
		if contract.TerminalJob(state) {
			logDoc["endDate"] = stamp
		}
		if err := contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logDoc.String("logId"), logDoc); err != nil {
			return "", err
		}
	}
	return state, nil
}

func StoreControlInputs(job contract.Document, inputs map[string]contract.Document) {
	items := make([]contract.Document, 0, len(inputs))
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		param := maps.Clone(inputs[key])
		items = append(items, param)
	}
	job["inputParams"] = items
}

func (s Service) ControlInputs(ctx context.Context, tx *sql.Tx, app string, job contract.Document) (map[string]contract.Document, *RuntimeWork, error) {
	if job["runtimeGlobalWork"] != true {
		input, err := ReadDeploymentInputs(job)
		return input, nil, err
	}
	work, found, err := s.ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil {
		return nil, nil, err
	}
	if !found || job.String("createBy") != work.Actor {
		return nil, nil, contract.ModelError("部署作业缺少本环境的受理记录")
	}
	return work.Inputs, &work, nil
}

func (s Service) WriteControlInputs(ctx context.Context, tx *sql.Tx, job contract.Document, work *RuntimeWork, inputs map[string]contract.Document) error {
	if work == nil {
		StoreControlInputs(job, inputs)
		return nil
	}
	if err := s.UpdateRuntimeWorkInputs(ctx, tx, *work, inputs); err != nil {
		return err
	}
	job["inputParams"] = ModelInstallOutputMetadata(*work, inputs)
	return nil
}

func VerifiedInstallHostMatches(host contract.VerifiedInstallHost, input contract.Document) bool {
	if input.String("type") != "hosts" {
		return false
	}
	hosts, err := ControlHosts(input)
	return err == nil && len(hosts) == 1 && hosts[0].String("hostName") == host.Name &&
		hosts[0].String("ip") == host.Address && hosts[0].String("desc") == "true"
}

// ModelInstallOutputMetadata keeps ordinary and protected inputs private,
// publishing only the host tuple actually verified for this installation while
// it is the current value.
func ModelInstallOutputMetadata(work RuntimeWork, inputs map[string]contract.Document) []contract.Document {
	items := RuntimeWorkInputMetadata(inputs, nil)
	for _, item := range items {
		key := item.String("key")
		if host, ok := work.MinionOutputs[key]; ok && VerifiedInstallHostMatches(host, inputs[key]) {
			item["value"] = host.Value()
		}
	}
	return items
}

// ModelStepGraphClaimAllowed checks that a fixed-supervisor model step still
// belongs to a released graph.
func ModelStepGraphClaimAllowed(ctx context.Context, tx *sql.Tx, project, app, actor, modelJob, modelTask, kind string, providers ...*contract.Provider) (bool, bool, error) {
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, modelJob, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	task, err := ReadResourceJobTask(ctx, tx, app, modelJob, modelTask)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if task.String("taskType") != kind || !ModelTaskMember(job, modelTask, kind) {
		return false, false, nil
	}
	paused := task.String("status") == "stop"
	if !paused && task.String("status") != "running" {
		return false, false, nil
	}
	group := job.String("groupId")
	seen := map[string]bool{}
	for {
		id := job.String("jobId")
		if id == "" || seen[id] || len(seen) > 30 || job.String("createBy") != actor || job.String("groupId") != group ||
			job["runtimeGlobalWork"] != true || (kind == "sendFile" && !contract.ControlPlugin(contract.DeploymentDriver(job)) || kind != "sendFile" && !contract.SupportsModelMinion(contract.DeploymentDriver(job))) {
			return false, false, nil
		}
		seen[id] = true
		switch job.String("status") {
		case "stop":
			paused = true
		case "running", "create":
		default:
			return false, false, nil
		}
		parentID := job.String("parentId")
		if parentID == "" {
			break
		}
		parent, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, parentID, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if !LinkedControlChild(parent, job) || job.String("controlReleasedBy") != parentID {
			return false, false, nil
		}
		job = parent
	}
	if group != "" {
		run, err := FindRunForMember(ctx, tx, app, job)
		if err != nil {
			return false, false, err
		}
		if run == nil || run.String("createBy") != actor {
			return false, false, nil
		}
		switch run.String("status") {
		case "stop":
			paused = true
		case "create", "running":
		default:
			return false, false, nil
		}
	}
	return !paused, paused, nil
}

func ModelTaskMember(job contract.Document, id, kind string) bool {
	for _, ref := range job.Objects("taskList") {
		if ref.String("taskId") == id && ref.String("taskType") == kind {
			return true
		}
	}
	return false
}
