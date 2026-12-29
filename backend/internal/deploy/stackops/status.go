package stackops

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/deploy/stack"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func statusError(w http.ResponseWriter, err error) {
	var re *httpx.ReleaseError
	switch {
	case errors.Is(err, errCommandJobMissing):
		httpx.Fail(w, 404, errCommandJobMissing.Error())
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "运维堆栈不存在或不可访问")
	case errors.Is(err, stack.ErrCheckDenied):
		httpx.Fail(w, 403, stack.ErrCheckDenied.Error())
	case errors.Is(err, stack.ErrCheckChanged), errors.Is(err, stack.ErrCheckUnbound):
		httpx.Fail(w, 409, stack.ErrCheckChanged.Error())
	case errors.Is(err, stack.ErrNoChecks):
		httpx.FailField(w, "statusChecks", stack.ErrNoChecks.Error())
	case errors.Is(err, stack.ErrCheckConfig):
		httpx.FailField(w, "statusChecks", stack.ErrCheckConfig.Error())
	case errors.As(err, &re) && re.Code == httpx.ErrCodeProductionConfirmRequired:
		httpx.RespondReleaseError(w, re)
	default:
		httpx.InternalError(w, err)
	}
}

func (s *Service) scope(r *http.Request, actor, confirm string) stack.CheckScope {
	return stack.CheckScope{Env: r.PathValue("environment"), ID: r.PathValue("stackId"), Actor: actor,
		Confirm: confirm, Request: r, Select: s.SelectMemberSteps}
}

// 视图与回执在同一快照内核对访问范围、堆栈绑定和成员，再释放连接并输出结果。
func (s *Service) readStackOps(mode stack.OpsRead) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
		if !ok {
			return
		}
		job, name := r.PathValue("jobId"), r.PathValue("commandName")
		if mode == stack.CommandReceipt && (len(job) != 32 || name == "" || name != strings.TrimSpace(name) || strings.Trim(job, "0123456789abcdef") != "") {
			httpx.Fail(w, 400, "命令名称或作业编号无效")
			return
		}
		ctx := r.Context()
		scope := s.scope(r, actor.ID, "")
		db, err := s.OpenEnvDB(ctx, scope.Env)
		if err != nil {
			statusError(w, err)
			return
		}
		var view any
		err = store.ReadSnapshot(ctx, db, func(tx *sql.Tx) error {
			if err := scope.Authorize(ctx, tx, mode); err != nil {
				return err
			}
			b, err := scope.Read(ctx, tx, mode)
			if err != nil {
				return err
			}
			if mode == stack.CommandReceipt {
				view, err = s.readCommandJob(ctx, tx, b, name, job)
				if errors.Is(err, sql.ErrNoRows) {
					return errCommandJobMissing
				}
			} else {
				view = statusView(b)
			}
			return err
		})
		if err != nil {
			statusError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, view)
	}
}

// StackOpsView is what the operations tab of one stack shows: its commands, its
// checks and the last check run. Without members neither can be run, for the
// reason given.
type StackOpsView struct {
	StackID            string                `json:"stackId" label:"堆栈编号"`
	TemplateID         string                `json:"templateId" label:"模板编号"`
	TemplateVersion    string                `json:"templateVersion" label:"模板版本"`
	HasNewerOpsConfig  bool                  `json:"hasNewerOpsConfig" label:"模板其他版本有运维配置"`
	Commands           []StackOpsViewCommand `json:"commands" label:"运维命令" required:"true"`
	CommandBinding     string                `json:"commandBinding,omitempty" label:"命令绑定摘要"`
	StatusChecks       []StackOpsViewCheck   `json:"statusChecks" label:"状态检查" required:"true"`
	Members            []stack.CheckMember   `json:"members" label:"检查和命令的目标主机" required:"true"`
	UnavailableReason  string                `json:"unavailableReason,omitempty" label:"没有目标主机的原因"`
	CheckBinding       string                `json:"checkBinding,omitempty" label:"检查绑定摘要"`
	CheckSequence      int64                 `json:"checkSequence" label:"检查序号"`
	CheckState         string                `json:"checkState" label:"最近一次检查的状态" enum:"none,running,complete,unknown"`
	StatusCheckResults []stack.MemberResult  `json:"statusCheckResults" label:"最近一次检查的结果" required:"true"`
	LastStatusCheckAt  string                `json:"lastStatusCheckAt,omitempty" label:"最近一次检查的结束时间"`
}

type StackOpsViewCommand struct {
	ID           string `json:"id" label:"命令编号"`
	CommandName  string `json:"commandName" label:"运维命令名称"`
	ScriptStatus string `json:"scriptStatus" label:"脚本登记状态"`
}

type StackOpsViewCheck struct {
	ID             string `json:"id" label:"检查编号"`
	Name           string `json:"name" label:"状态检查名称"`
	CheckType      string `json:"checkType" label:"检查类型" enum:"http,tcp,process,script"`
	TimeoutSeconds int    `json:"timeoutSeconds" label:"超时时间（秒）"`
}

func statusView(b *stack.OpsBinding) StackOpsView {
	c, state := b.Config, b.VisibleState()
	out := StackOpsView{
		StackID: b.ID, TemplateID: c.TemplateID, TemplateVersion: c.TemplateVersion, HasNewerOpsConfig: c.HasNewerOpsConfig,
		Commands: []StackOpsViewCommand{}, CommandBinding: b.CommandBinding,
		UnavailableReason: b.UnavailableReason,
		StatusChecks:      []StackOpsViewCheck{}, Members: b.Members,
		CheckSequence: state.Sequence, CheckState: state.Status, StatusCheckResults: state.Results, LastStatusCheckAt: state.Finished,
	}
	for _, chk := range c.StatusChecks {
		out.StatusChecks = append(out.StatusChecks, StackOpsViewCheck{ID: chk.ID, Name: chk.Name, CheckType: chk.CheckType, TimeoutSeconds: chk.TimeoutSeconds})
	}
	for _, cmd := range c.Commands {
		out.Commands = append(out.Commands, StackOpsViewCommand{ID: cmd.ID, CommandName: cmd.CommandName, ScriptStatus: cmd.ScriptStatus})
	}
	if len(c.StatusChecks) > 0 {
		out.CheckBinding = b.Binding
	}
	return out
}

// DeployStackOpsStatusCheckRequest is the request payload for POST /environments/{environment}/deploy/stacks/{stackId}/ops/status/check (G01).
type DeployStackOpsStatusCheckRequest struct {
	Confirm  string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境触发状态检查时须填写当前环境名称"`
	Expected string `json:"expectedBinding,omitempty" label:"期望检查绑定摘要" desc:"运维视图返回的 checkBinding，已变化时返回 409"`
	Sequence *int64 `json:"expectedCheckSequence,omitempty" label:"期望检查序号" desc:"运维视图返回的 checkSequence，期间有人检查过时返回 409"`
}

// StackCheckRun is the result of one check run over the whole stack.
type StackCheckRun struct {
	StackID       string               `json:"stackId" label:"堆栈编号"`
	CheckSequence int64                `json:"checkSequence" label:"检查序号"`
	CheckState    string               `json:"checkState" label:"检查状态" enum:"complete,unknown"`
	Verdict       string               `json:"verdict" label:"整体结论"`
	Results       []stack.MemberResult `json:"results" label:"逐项结果" required:"true"`
}

func (s *Service) triggerStackOpsStatusCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var req DeployStackOpsStatusCheckRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	ctx := r.Context()
	db, err := s.OpenEnvDB(ctx, r.PathValue("environment"))
	if err != nil {
		statusError(w, err)
		return
	}
	scope := s.scope(r, actor.ID, req.Confirm)
	b, err := scope.Start(ctx, db, req.Expected, req.Sequence)
	if err != nil {
		statusError(w, err)
		return
	}
	results, runErr := s.runChecks(b.Context(ctx))
	if err = b.Finish(ctx, db, results, runErr); err != nil {
		statusError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, StackCheckRun{StackID: b.ID, CheckSequence: b.State.Sequence, CheckState: b.State.Status,
		Verdict: b.State.Verdict, Results: b.State.Results})
}

func (s *Service) runChecks(ctx context.Context) ([]observe.CheckResult, error) {
	b := stack.ActiveCheck(ctx)
	if b == nil || b.Env == "" || s.RunNodeServiceCheck == nil {
		return nil, stack.ErrCheckUnbound
	}
	results := []observe.CheckResult{}
	for _, c := range b.Config.StatusChecks {
		def := b.Definition(c)
		run, err := s.RunNodeServiceCheck(ctx, b.Env, b.Actor, def, def.Config.TargetHosts, observe.TriggerStack, b.ID)
		if err != nil {
			return nil, err
		}
		if run.CheckID != def.ID || run.EnvID != b.Env || run.TriggerRef != b.ID || run.TriggerType != observe.TriggerStack || run.ID == "" {
			return nil, stack.ErrCheckChanged
		}
		for _, r := range run.Results {
			if r.CheckID != def.ID || r.RunID != run.ID {
				return nil, stack.ErrCheckChanged
			}
			r.CheckID = c.ID
			results = append(results, r)
		}
	}
	return results, nil
}
