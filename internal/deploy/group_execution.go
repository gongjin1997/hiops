package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s service) registerGroupExecution(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+GroupPrefix+"/deploy", access(s.handle(s.deployGroup)))
	m.Handle("POST "+GroupPrefix+"/stop/{id}", access(s.handle(s.stopGroup)))
}

func (s service) deployGroup(r *http.Request, in document) (reply, error) {
	id, name := in.string("groupId"), strings.TrimSpace(in.string("jobName"))
	if id == "" || name == "" {
		return reply{}, modelError("运行组ID和任务名称不能为空")
	}
	timeout, err := strconv.Atoi(in.string("timeout"))
	if err != nil || timeout < 1 || timeout > 7*24*3600 {
		return reply{}, modelError("超时时间须为 1 到 604800 秒")
	}
	targetEnv := strings.TrimSpace(in.string("targetEnvironment"))
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(in.string("environment"))
	}
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(r.Header.Get("X-Target-Environment"))
	}
	changePlanID := strings.TrimSpace(in.string("changePlanId"))
	if changePlanID == "" {
		changePlanID = strings.TrimSpace(r.Header.Get("X-Change-Plan-Id"))
	}
	input, err := readDeploymentInputs(in)
	if err != nil {
		return reply{}, err
	}
	groupVersion := strings.TrimSpace(in.string("groupVersion"))
	ctx, app, actor := modelDeploymentContext(r), appID(r), r.Header.Get("userid")
	run, err := s.admitWithDeploymentDefaults(ctx, app, actor, func(tx *sql.Tx, defaults *deploymentDefaultInputs) (document, error) {
		doc, jobs, err := s.submitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, GroupPrefix+"/deploy", id, groupVersion, name, timeout, input, nil, defaults)
		if err != nil {
			return nil, err
		}
		resolvedTarget, verifiedChange := targetEnv, changePlanID
		if s.authorizeProtectedTarget != nil {
			hosts, hasHostSteps := collectPlanDeploymentHosts(jobs)
			resolvedTarget, verifiedChange, err = s.authorizeProtectedTarget(ctx, tx, targetEnv, changePlanID, hosts, !hasHostSteps)
			if err != nil {
				return nil, modelError(err.Error())
			}
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				doc["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				doc["changePlanId"] = verifiedChange
			}
			if err := saveDocument(ctx, tx, modelGroupJobFamily, doc.string("id"), doc); err != nil {
				return nil, err
			}
		}
		return doc, nil
	})
	if err != nil {
		return reply{}, err
	}
	s.record(r, "group.deploy", run.string("id"))
	return reply{Code: "200", Data: run}, nil
}

func createLocalGroupRun(ctx context.Context, tx *sql.Tx, app, actor, id, name string, timeout int,
	input map[string]document, memberInputs map[string]map[string]document) (document, error) {
	return (service{}).submitDeploymentGroup(ctx, tx, app, actor, "", id, name, timeout, input, memberInputs)
}

func (s service) submitDeploymentGroup(ctx context.Context, tx *sql.Tx, app, actor, action, id, name string, timeout int,
	input map[string]document, memberInputs map[string]map[string]document) (document, error) {
	return s.submitDeploymentGroupWithDefaults(ctx, tx, app, actor, action, id, name, timeout, input, memberInputs, s.localDeploymentDefaults(app, actor, action))
}

func (s service) submitDeploymentGroupWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, id, name string, timeout int,
	input map[string]document, memberInputs map[string]map[string]document, defaults *deploymentDefaultInputs) (document, error) {
	return s.submitDeploymentGroupVersionWithDefaults(ctx, tx, app, actor, action, id, "", name, timeout, input, memberInputs, defaults)
}

func (s service) submitDeploymentGroupVersionWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, id, groupVersion, name string, timeout int,
	input map[string]document, memberInputs map[string]map[string]document, defaults *deploymentDefaultInputs) (document, error) {
	run, _, err := s.submitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, action, id, groupVersion, name, timeout, input, memberInputs, defaults)
	return run, err
}

func (s service) submitDeploymentGroupVersionWithDefaultsAndJobs(ctx context.Context, tx *sql.Tx, app, actor, action, id, groupVersion, name string, timeout int,
	input map[string]document, memberInputs map[string]map[string]document, defaults *deploymentDefaultInputs) (document, []*deploymentJob, error) {
	group, err := findGroupForDeployment(ctx, tx, app, id, groupVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, modelError("运行组不存在或不可部署")
	}
	if err != nil {
		return nil, nil, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'jobName'=$3)`, modelGroupJobFamily, app, name).Scan(&duplicate); err != nil {
		return nil, nil, err
	}
	if duplicate {
		return nil, nil, modelError("运行组任务重复")
	}
	configuration := group.string("defaultFlageId")
	var values map[string]document
	if defaults != nil && configuration == "global" {
		requirements, err := groupParameters(ctx, tx, app, group)
		if err != nil {
			return nil, nil, err
		}
		values, err = defaults.globalInputs(ctx, tx, requirements, input)
		if err != nil {
			return nil, nil, err
		}
	} else {
		values, err = groupConfigurationInputs(ctx, tx, app, configuration)
	}
	if err != nil {
		return nil, nil, err
	}
	runID, now := uuid(), time.Now().Format(timeFormat)
	run := document{"id": runID, "groupId": id, "groupName": group["groupName"], "groupVersion": group.string("groupVersion"), "serviceName": group["serviceName"],
		"microService": group["microService"], "jobName": name, "status": "success", "appId": app, "createBy": actor,
		"createTime": now, "endTime": now, "timeout": timeout, "executor": "local-control"}
	var jobs []*deploymentJob
	members := []document{}
	var size int
	for _, member := range group.objects("amMembers") {
		jobName := name + "_" + member.string("aliaName")
		jobArgs := document{"jobName": jobName, "timeOut": strconv.Itoa(timeout), "regions": configuration}
		if mVer := strings.TrimSpace(member.string("amVersion")); mVer != "" {
			jobArgs["amVersion"] = mVer
		}
		if jobArgs.string("regions") == "" {
			jobArgs["regions"] = "global"
		}
		modelID := member.string("amId")
		parameters := input
		if mapped := memberInputs[member.string("aliaName")]; mapped != nil {
			parameters = mapped
		} else if mapped := memberInputs[modelID]; mapped != nil {
			parameters = mapped
		}
		parameters = mergeDeploymentInputs(values, parameters)
		plan, err := buildDeploymentJob(ctx, tx, app, actor, jobArgs, modelID, "", runID, parameters, map[string]bool{}, &size, action != "", defaults)
		if err != nil {
			return nil, nil, err
		}
		jobs = append(jobs, plan)
		members = append(members, document{"amId": modelID, "amName": plan.model["amName"], "amVersion": plan.model.string("amVersion"), "jobId": plan.job["jobId"],
			"jobName": jobName, "status": "success", "startTime": now, "endTime": now})
	}
	if len(jobs) == 0 {
		return nil, nil, modelError("运行组成员缺失")
	}
	binding, err := s.deploymentRuntimeBinding(ctx, tx, app, actor, action, jobs)
	if err != nil {
		return nil, nil, err
	}
	if binding == "" {
		if err := resolveGroupSignals(jobs); err != nil {
			return nil, nil, err
		}
	} else {
		run["runtimeGlobalWork"], run["status"] = true, "create"
		delete(run, "endTime")
		for i, job := range jobs {
			if err := job.applyInputDefaults(true); err != nil {
				return nil, nil, err
			}
			job.seedRuntimeGroupChildren()
			members[i]["status"] = "create"
			delete(members[i], "startTime")
			delete(members[i], "endTime")
		}
	}
	for _, job := range jobs {
		if defaults != nil && defaults.protected {
			job.protectedDefaults = true
		}
		if err := s.saveDeploymentPlan(ctx, tx, app, job, binding, action); err != nil {
			return nil, nil, err
		}
	}
	run["groupMembers"] = members
	if err := saveDocument(ctx, tx, modelGroupJobFamily, runID, run); err != nil {
		return nil, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=jsonb_set(payload,'{deployNum}',
 to_jsonb(CASE WHEN (payload->>'deployNum') ~ '^[0-9]{1,18}$' THEN (payload->>'deployNum')::bigint+1 ELSE 1 END))
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, modelGroupFamily, id, app); err != nil {
		return nil, nil, err
	}
	if err := incrementVersionedGroupDeployNum(ctx, tx, app, id, group.string("groupVersion")); err != nil {
		return nil, nil, err
	}
	return run, jobs, nil
}

// An installed label belongs to this application. The original global branch
// has a separate Runtime provider contract.
func groupConfigurationInputs(ctx context.Context, tx *sql.Tx, app, configuration string) (map[string]document, error) {
	if configuration == "" || configuration == "global" {
		return nil, nil
	}
	raw, err := readExportConfig(ctx, tx, app, configuration)
	if err != nil {
		return nil, err
	}
	config, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	defaults := make(map[string]document)
	for _, param := range config.objects("configs") {
		if param["value"] != nil && param["redacted"] != true {
			key := param.string("key")
			defaults[key] = document{"key": key, "type": param["type"], "value": param["value"]}
		}
	}
	return defaults, nil
}

func (s service) stopGroup(r *http.Request, _ document) (reply, error) {
	ctx, app, id := r.Context(), appID(r), r.PathValue("id")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	run, err := findDocument(ctx, tx, modelGroupJobFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("运行组任务不存在或不可访问")
	}
	if err != nil {
		return reply{}, err
	}
	if terminalJob(run.string("status")) {
		return reply{}, modelError("当前运行组已结束")
	}
	now := time.Now().Format(timeFormat)
	if err := stopGroupMemberJobs(ctx, tx, app, now, run); err != nil {
		return reply{}, err
	}
	run["status"], run["endTime"] = "stop", now
	if err := saveDocument(ctx, tx, modelGroupJobFamily, id, run); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "group.stop", id)
	return reply{Code: "200"}, nil
}

func stopGroupMemberJobs(ctx context.Context, tx *sql.Tx, app, now string, run document) error {
	visited := map[string]bool{}
	for _, member := range run.objects("groupMembers") {
		if terminalJob(member.string("status")) {
			continue
		}
		job, err := resolveRunMember(ctx, tx, app, run, member)
		if err != nil {
			return err
		}
		member["jobId"] = job["jobId"]
		if terminalJob(job.string("status")) {
			member["status"], member["endTime"] = job["status"], job["endDate"]
			continue
		}
		if err := terminateJobGraph(ctx, tx, app, job, "stop", now, visited); err != nil {
			return err
		}
		if job.string("stopScope") == "scheduler" {
			run["stopScope"] = "scheduler"
		}
		member["status"], member["endTime"] = "stop", now
	}
	return nil
}
