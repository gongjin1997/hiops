package group

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
)

func (s Service) RegisterGroupExecution(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.GroupPrefix+"/deploy", access(s.Handle(s.deployGroup)))
	m.Handle("POST "+contract.GroupPrefix+"/stop/{id}", access(s.Handle(s.stopGroup)))
}

func (s Service) deployGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	id, name := in.String("groupId"), strings.TrimSpace(in.String("jobName"))
	if id == "" || name == "" {
		return contract.Reply{}, contract.ModelError("运行组ID和任务名称不能为空")
	}
	timeout, err := strconv.Atoi(in.String("timeout"))
	if err != nil || timeout < 1 || timeout > 7*24*3600 {
		return contract.Reply{}, contract.ModelError("超时时间须为 1 到 604800 秒")
	}
	targetEnv := strings.TrimSpace(in.String("targetEnvironment"))
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(in.String("environment"))
	}
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(r.Header.Get("X-Target-Environment"))
	}
	changePlanID := strings.TrimSpace(in.String("changePlanId"))
	if changePlanID == "" {
		changePlanID = strings.TrimSpace(r.Header.Get("X-Change-Plan-Id"))
	}
	input, err := runconfig.ReadDeploymentInputs(in)
	if err != nil {
		return contract.Reply{}, err
	}
	groupVersion := strings.TrimSpace(in.String("groupVersion"))
	ctx, app, actor := modelfile.ModelDeploymentContext(r), contract.AppID(r), r.Header.Get("userid")
	run, err := s.AdmitWithDeploymentDefaults(ctx, app, actor, func(tx *sql.Tx, defaults *DeploymentDefaultInputs) (contract.Document, error) {
		doc, jobs, err := s.SubmitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, contract.GroupPrefix+"/deploy", id, groupVersion, name, timeout, input, nil, defaults)
		if err != nil {
			return nil, err
		}
		resolvedTarget, verifiedChange := targetEnv, changePlanID
		if s.AuthorizeProtectedTarget != nil {
			hosts, hasHostSteps, hasDynamicHosts := CollectPlanDeploymentHosts(jobs)
			resolvedTarget, verifiedChange, err = s.AuthorizeProtectedTarget(ctx, tx, targetEnv, changePlanID, hosts, !hasHostSteps, hasDynamicHosts)
			if err != nil {
				return nil, contract.ModelError(err.Error())
			}
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				doc["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				doc["changePlanId"] = verifiedChange
			}
			if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, doc.String("id"), doc); err != nil {
				return nil, err
			}
		}
		return doc, nil
	})
	if err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "group.deploy", run.String("id"))
	return contract.Reply{Code: "200", Data: run}, nil
}

func createLocalGroupRun(ctx context.Context, tx *sql.Tx, app, actor, id, name string, timeout int,
	input map[string]contract.Document, memberInputs map[string]map[string]contract.Document) (contract.Document, error) {
	return (Service{}).submitDeploymentGroup(ctx, tx, app, actor, "", id, name, timeout, input, memberInputs)
}

func (s Service) submitDeploymentGroup(ctx context.Context, tx *sql.Tx, app, actor, action, id, name string, timeout int,
	input map[string]contract.Document, memberInputs map[string]map[string]contract.Document) (contract.Document, error) {
	return s.submitDeploymentGroupWithDefaults(ctx, tx, app, actor, action, id, name, timeout, input, memberInputs, s.LocalDeploymentDefaults(app, actor, action))
}

func (s Service) submitDeploymentGroupWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, id, name string, timeout int,
	input map[string]contract.Document, memberInputs map[string]map[string]contract.Document, defaults *DeploymentDefaultInputs) (contract.Document, error) {
	return s.submitDeploymentGroupVersionWithDefaults(ctx, tx, app, actor, action, id, "", name, timeout, input, memberInputs, defaults)
}

func (s Service) submitDeploymentGroupVersionWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, id, groupVersion, name string, timeout int,
	input map[string]contract.Document, memberInputs map[string]map[string]contract.Document, defaults *DeploymentDefaultInputs) (contract.Document, error) {
	run, _, err := s.SubmitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, action, id, groupVersion, name, timeout, input, memberInputs, defaults)
	return run, err
}

func (s Service) SubmitDeploymentGroupVersionWithDefaultsAndJobs(ctx context.Context, tx *sql.Tx, app, actor, action, id, groupVersion, name string, timeout int,
	input map[string]contract.Document, memberInputs map[string]map[string]contract.Document, defaults *DeploymentDefaultInputs) (contract.Document, []*contract.DeploymentJob, error) {
	group, err := model.FindGroupForDeployment(ctx, tx, app, id, groupVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, contract.ModelError("运行组不存在或不可部署")
	}
	if err != nil {
		return nil, nil, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_run_group_stacks
WHERE payload->>'appId'=$1 AND payload->>'jobName'=$2)`, app, name).Scan(&duplicate); err != nil {
		return nil, nil, err
	}
	if duplicate {
		return nil, nil, contract.ModelError("运行组任务重复")
	}
	configuration := group.String("defaultFlageId")
	var values map[string]contract.Document
	if defaults != nil && configuration == "global" {
		requirements, err := model.GroupParameters(ctx, tx, app, group)
		if err != nil {
			return nil, nil, err
		}
		values, err = defaults.GlobalInputs(ctx, tx, requirements, input)
		if err != nil {
			return nil, nil, err
		}
	} else {
		values, err = GroupConfigurationInputs(ctx, tx, app, configuration)
	}
	if err != nil {
		return nil, nil, err
	}
	runID, now := contract.UUID(), time.Now().Format(contract.TimeFormat)
	run := contract.Document{"id": runID, "groupId": id, "groupName": group["groupName"], "groupVersion": group.String("groupVersion"), "serviceName": group["serviceName"],
		"microService": group["microService"], "jobName": name, "status": "success", "appId": app, "createBy": actor,
		"createTime": now, "endTime": now, "timeout": timeout, "executor": "local-control"}
	var jobs []*contract.DeploymentJob
	members := []contract.Document{}
	var size int
	for _, member := range group.Objects("amMembers") {
		jobName := name + "_" + member.String("aliaName")
		jobArgs := contract.Document{"jobName": jobName, "timeOut": strconv.Itoa(timeout), "regions": configuration}
		if mVer := strings.TrimSpace(member.String("amVersion")); mVer != "" {
			jobArgs["amVersion"] = mVer
		}
		if jobArgs.String("regions") == "" {
			jobArgs["regions"] = "global"
		}
		modelID := member.String("amId")
		parameters := input
		if mapped := memberInputs[member.String("aliaName")]; mapped != nil {
			parameters = mapped
		} else if mapped := memberInputs[modelID]; mapped != nil {
			parameters = mapped
		}
		parameters = MergeDeploymentInputs(values, parameters)
		plan, err := BuildDeploymentJob(ctx, tx, app, actor, jobArgs, modelID, "", runID, parameters, map[string]bool{}, &size, action != "", defaults)
		if err != nil {
			return nil, nil, err
		}
		jobs = append(jobs, plan)
		members = append(members, contract.Document{"amId": modelID, "amName": plan.Model["amName"], "amVersion": plan.Model.String("amVersion"), "jobId": plan.Job["jobId"],
			"jobName": jobName, "status": "success", "startTime": now, "endTime": now})
	}
	if len(jobs) == 0 {
		return nil, nil, contract.ModelError("运行组成员缺失")
	}
	binding, err := s.deploymentRuntimeBinding(ctx, tx, app, actor, action, jobs)
	if err != nil {
		return nil, nil, err
	}
	if binding == "" {
		if err := ResolveGroupSignals(jobs); err != nil {
			return nil, nil, err
		}
	} else {
		run["runtimeGlobalWork"], run["status"] = true, "create"
		delete(run, "endTime")
		for i, job := range jobs {
			if err := applyInputDefaults(job, true); err != nil {
				return nil, nil, err
			}
			seedRuntimeGroupChildren(job)
			members[i]["status"] = "create"
			delete(members[i], "startTime")
			delete(members[i], "endTime")
		}
	}
	if err := CheckSameTargetActiveDeploymentTx(ctx, tx, app, jobs); err != nil {
		return nil, nil, err
	}
	for _, job := range jobs {
		if defaults != nil && defaults.protected {
			job.ProtectedDefaults = true
		}
		if err := s.saveDeploymentPlan(ctx, tx, app, job, binding, action); err != nil {
			return nil, nil, err
		}
	}
	run["groupMembers"] = members
	if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, runID, run); err != nil {
		return nil, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploy_run_groups SET payload=jsonb_set(payload,'{deployNum}',
 to_jsonb(CASE WHEN (payload->>'deployNum') ~ '^[0-9]{1,18}$' THEN (payload->>'deployNum')::bigint+1 ELSE 1 END))
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.ModelGroupFamily, id, app); err != nil {
		return nil, nil, err
	}
	if err := model.IncrementVersionedGroupDeployNum(ctx, tx, app, id, group.String("groupVersion")); err != nil {
		return nil, nil, err
	}
	return run, jobs, nil
}

// An installed label belongs to this application. The original global branch
// has a separate Runtime provider contract.
func GroupConfigurationInputs(ctx context.Context, tx *sql.Tx, app, configuration string) (map[string]contract.Document, error) {
	if configuration == "" || configuration == "global" {
		return nil, nil
	}
	raw, err := attachment.ReadExportConfig(ctx, tx, app, configuration)
	if err != nil {
		return nil, err
	}
	config, err := contract.DecodeDocument(raw)
	if err != nil {
		return nil, err
	}
	defaults := make(map[string]contract.Document)
	for _, param := range config.Objects("configs") {
		if param["value"] != nil && param["redacted"] != true {
			key := param.String("key")
			defaults[key] = contract.Document{"key": key, "type": param["type"], "value": param["value"]}
		}
	}
	return defaults, nil
}

func (s Service) stopGroup(r *http.Request, _ contract.Document) (contract.Reply, error) {
	ctx, app, id := r.Context(), contract.AppID(r), r.PathValue("id")
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	run, err := contract.FindDocument(ctx, tx, contract.ModelGroupJobFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("运行组任务不存在或不可访问")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if contract.TerminalJob(run.String("status")) {
		return contract.Reply{}, contract.ModelError("当前运行组已结束")
	}
	now := time.Now().Format(contract.TimeFormat)
	if err := stopGroupMemberJobs(ctx, tx, app, now, run); err != nil {
		return contract.Reply{}, err
	}
	run["status"], run["endTime"] = "stop", now
	if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, id, run); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "group.stop", id)
	return contract.Reply{Code: "200"}, nil
}

func stopGroupMemberJobs(ctx context.Context, tx *sql.Tx, app, now string, run contract.Document) error {
	visited := map[string]bool{}
	for _, member := range run.Objects("groupMembers") {
		if contract.TerminalJob(member.String("status")) {
			continue
		}
		job, err := resolveRunMember(ctx, tx, app, run, member)
		if err != nil {
			return err
		}
		member["jobId"] = job["jobId"]
		if contract.TerminalJob(job.String("status")) {
			member["status"], member["endTime"] = job["status"], job["endDate"]
			continue
		}
		if err := terminateJobGraph(ctx, tx, app, job, "stop", now, visited); err != nil {
			return err
		}
		if job.String("stopScope") == "scheduler" {
			run["stopScope"] = "scheduler"
		}
		member["status"], member["endTime"] = "stop", now
	}
	return nil
}
