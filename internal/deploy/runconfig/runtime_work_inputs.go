package runconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

const RuntimeWorkSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `appmodel_runtime_work (
 job_id text PRIMARY KEY,
 family text NOT NULL DEFAULT 'dp_appmodel_job_t' CHECK (family='dp_appmodel_job_t'),
 app_id text NOT NULL, actor text NOT NULL, binding text NOT NULL, action text NOT NULL,
 sealed_inputs bytea NOT NULL,
 pending_task text, pending_item integer, pending_attempt text, pending_request bytea,
 CHECK (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=0 OR
   (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=4 AND pending_task<>'' AND pending_item>=0 AND pending_attempt<>'' AND octet_length(pending_request)>0)),
 FOREIGN KEY (family,job_id) REFERENCES ` + store.LegacyTablePrefix + `deployment_doc(family,id) ON DELETE CASCADE
);`

// RuntimeWorkSplitSchema creates the runtime work table referencing the split deploy_stacks table (P4-12).
const RuntimeWorkSplitSchema = `CREATE TABLE IF NOT EXISTS ` + store.LegacyTablePrefix + `appmodel_runtime_work (
 job_id text PRIMARY KEY,
 family text NOT NULL DEFAULT 'dp_appmodel_job_t' CHECK (family='dp_appmodel_job_t'),
 app_id text NOT NULL, actor text NOT NULL, binding text NOT NULL, action text NOT NULL,
 sealed_inputs bytea NOT NULL,
 pending_task text, pending_item integer, pending_attempt text, pending_request bytea,
 CHECK (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=0 OR
   (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=4 AND pending_task<>'' AND pending_item>=0 AND pending_attempt<>'' AND octet_length(pending_request)>0)),
 FOREIGN KEY (family,job_id) REFERENCES deploy_stacks(family,id) ON DELETE CASCADE
);`

type RuntimeWork struct {
	UpdateConfigBinding, UpdateConfigGraph string
	UpdateConfigSteps                      map[string]contract.AdmittedModelUpdateConfig
	FileBinding, FileApproval              string
	FileRules                              map[string]string
	FileSteps                              map[string]contract.ModelFileStep
	FileGraph                              string
	ScriptBinding, ScriptApproval          string
	ScriptGraph                            string
	ScriptSteps                            map[string]contract.ModelScriptStep
	APIBinding, APIGraph                   string
	APISteps                               map[string]contract.ModelSendAPIStep
	ResourceBinding, ResourceGraph         string
	ResourceSteps                          map[string]contract.ModelResourceStep
	CatalogBinding                         string
	CatalogSteps                           map[string]contract.CatalogStep
	MinionBinding                          string
	MinionSteps                            map[string]contract.AdmittedInstallStep
	MinionOutputs                          map[string]contract.VerifiedInstallHost
	JobID, AppID, Actor, Binding, Action   string
	Inputs                                 map[string]contract.Document
	ProtectedDefaults                      bool
	PendingTask, PendingAttempt            sql.NullString
	PendingItem                            sql.NullInt64
	PendingRequest                         []byte
}

// DeploymentGraphBinding retains each driver's domain so earlier sealed work
// still verifies. Both the owned parent relationship and the ordered task IDs
// belong to the admission.
func DeploymentGraphBinding(domain string, job contract.Document, steps []contract.Document) string {
	fields := []string{domain, job.String("jobId"), job.String("appId"), job.String("amId"), job.String("parentId"), job.String("groupId"), job.String("createBy")}
	for _, r := range steps {
		fields = append(fields, r.String("taskType"), r.String("taskId"))
	}
	return contract.ResourceNetworkID(fields...)
}

func (work RuntimeWork) InputBinding() string {
	return strings.Join([]string{"appmodel-runtime-inputs-v1", work.JobID, work.AppID, work.Actor, work.Binding, work.Action}, "\x00")
}

func (work RuntimeWork) RequestBinding(taskID string, item int, attempt string) string {
	return strings.Join([]string{"appmodel-runtime-request-v1", work.JobID, work.AppID, work.Actor, work.Binding, work.Action,
		taskID, strconv.Itoa(item), attempt}, "\x00")
}

func (work *RuntimeWork) PublishModelInstallOutput(inputs map[string]contract.Document, name string, host contract.VerifiedInstallHost) {
	for key, item := range inputs {
		if key == name || item.String("key") == name || item.String("name") == name {
			delete(inputs, key)
			delete(work.MinionOutputs, key)
		}
	}
	if work.MinionOutputs == nil {
		work.MinionOutputs = make(map[string]contract.VerifiedInstallHost)
	}
	work.MinionOutputs[name] = host
	inputs[name] = contract.Document{"key": name, "type": "hosts", "value": host.Value()}
}

// CreateRuntimeWork creates work only for a job written by the local admission
// transaction. Matching the document's owner keeps the stored binding
// associated with that job.
func (s Service) CreateRuntimeWork(ctx context.Context, tx *sql.Tx, work RuntimeWork) error {
	if work.JobID == "" || work.AppID == "" || work.Actor == "" || work.Binding == "" || work.Action == "" {
		return contract.ModelError("运行作业缺少所属应用、执行账号、提供方或业务操作")
	}
	sealed, err := s.SealRuntimeWorkInputs(ctx, tx, work, work.Inputs)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`appmodel_runtime_work(job_id,app_id,actor,binding,action,sealed_inputs)
 SELECT d.id,$2,$3,$4,$5,$6 FROM deploy_stacks d
 WHERE d.family='dp_appmodel_job_t' AND d.id=$1 AND d.payload->>'appId'=$2 AND d.payload->>'createBy'=$3`,
		work.JobID, work.AppID, work.Actor, work.Binding, work.Action, sealed)
	return RequireRuntimeWorkRow(res, err)
}

// ReadRuntimeWork returns a clean miss for historical jobs without a private
// work row. A row with a different owner or unreadable inputs is an error.
func (s Service) ReadRuntimeWork(ctx context.Context, tx *sql.Tx, jobID, appID string) (RuntimeWork, bool, error) {
	work := RuntimeWork{JobID: jobID}
	var sealed []byte
	err := tx.QueryRowContext(ctx, `SELECT app_id,actor,binding,action,sealed_inputs,pending_task,pending_item,pending_attempt,pending_request
 FROM `+store.LegacyTablePrefix+`appmodel_runtime_work WHERE job_id=$1`, jobID).Scan(&work.AppID, &work.Actor, &work.Binding, &work.Action,
		&sealed, &work.PendingTask, &work.PendingItem, &work.PendingAttempt, &work.PendingRequest)
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeWork{}, false, nil
	}
	if err != nil {
		return RuntimeWork{}, false, err
	}
	if work.AppID != appID {
		return RuntimeWork{}, true, contract.ModelError("运行作业输入不属于当前应用")
	}
	raw, err := keyring.OpenWorkInput(ctx, tx, s.CredentialKey, work.InputBinding(), sealed)
	if err != nil {
		return RuntimeWork{}, true, contract.ModelError("无法读取运行作业输入")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&work.Inputs); err != nil {
		decoder = json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var envelope protectedRuntimeInputs
		if err := decoder.Decode(&envelope); err != nil || !envelope.ProtectedDefaults && envelope.UpdateConfigBinding == "" && len(envelope.UpdateConfigSteps) == 0 && envelope.FileBinding == "" && len(envelope.FileSteps) == 0 && envelope.ScriptBinding == "" && len(envelope.ScriptSteps) == 0 && envelope.APIBinding == "" && len(envelope.APISteps) == 0 && envelope.ResourceBinding == "" && len(envelope.ResourceSteps) == 0 && envelope.MinionBinding == "" && envelope.CatalogBinding == "" && len(envelope.CatalogSteps) == 0 {
			return RuntimeWork{}, true, contract.ModelError("运行作业输入格式无效")
		}
		work.UpdateConfigBinding, work.UpdateConfigGraph, work.UpdateConfigSteps = envelope.UpdateConfigBinding, envelope.UpdateConfigGraph, envelope.UpdateConfigSteps
		work.FileGraph = envelope.FileGraph
		work.FileBinding, work.FileApproval, work.FileRules, work.FileSteps = envelope.FileBinding, envelope.FileApproval, envelope.FileRules, envelope.FileSteps
		work.ScriptGraph, work.ScriptBinding, work.ScriptApproval, work.ScriptSteps = envelope.ScriptGraph, envelope.ScriptBinding, envelope.ScriptApproval, envelope.ScriptSteps
		work.APIGraph, work.APIBinding, work.APISteps = envelope.APIGraph, envelope.APIBinding, envelope.APISteps
		work.ResourceGraph, work.ResourceBinding, work.ResourceSteps = envelope.ResourceGraph, envelope.ResourceBinding, envelope.ResourceSteps
		work.CatalogBinding, work.CatalogSteps = envelope.CatalogBinding, envelope.CatalogSteps
		work.Inputs, work.ProtectedDefaults = envelope.Inputs, envelope.ProtectedDefaults
		work.MinionBinding, work.MinionSteps, work.MinionOutputs = envelope.MinionBinding, envelope.MinionSteps, envelope.MinionOutputs
	}
	if work.Inputs == nil {
		return RuntimeWork{}, true, contract.ModelError("运行作业输入格式无效")
	}
	return work, true, nil
}

// Stored only inside the authenticated private input blob, never taken from
// a user's supplied parameter fields. The v79 map decoder fails closed on it.
type protectedRuntimeInputs struct {
	UpdateConfigBinding string                                        `json:"updateConfigBinding,omitempty"`
	UpdateConfigGraph   string                                        `json:"updateConfigGraph,omitempty"`
	UpdateConfigSteps   map[string]contract.AdmittedModelUpdateConfig `json:"updateConfigSteps,omitempty"`
	FileGraph           string                                        `json:"fileGraph,omitempty"`
	FileBinding         string                                        `json:"fileBinding,omitempty"`
	FileApproval        string                                        `json:"fileApproval,omitempty"`
	FileRules           map[string]string                             `json:"fileRules,omitempty"`
	FileSteps           map[string]contract.ModelFileStep             `json:"fileSteps,omitempty"`
	ScriptGraph         string                                        `json:"scriptGraph,omitempty"`
	ScriptBinding       string                                        `json:"scriptBinding,omitempty"`
	ScriptApproval      string                                        `json:"scriptApproval,omitempty"`
	ScriptSteps         map[string]contract.ModelScriptStep           `json:"scriptSteps,omitempty"`
	APIGraph            string                                        `json:"apiGraph,omitempty"`
	APIBinding          string                                        `json:"apiBinding,omitempty"`
	APISteps            map[string]contract.ModelSendAPIStep          `json:"apiSteps,omitempty"`
	ResourceGraph       string                                        `json:"resourceGraph,omitempty"`
	ResourceBinding     string                                        `json:"resourceBinding,omitempty"`
	ResourceSteps       map[string]contract.ModelResourceStep         `json:"resourceSteps,omitempty"`
	CatalogBinding      string                                        `json:"catalogBinding,omitempty"`
	CatalogSteps        map[string]contract.CatalogStep               `json:"catalogSteps,omitempty"`
	MinionOutputs       map[string]contract.VerifiedInstallHost       `json:"minionOutputs,omitempty"`
	MinionBinding       string                                        `json:"minionBinding,omitempty"`
	MinionSteps         map[string]contract.AdmittedInstallStep       `json:"minionSteps,omitempty"`
	ProtectedDefaults   bool                                          `json:"protectedDefaults"`
	Inputs              map[string]contract.Document                  `json:"inputs"`
}

// UpdateRuntimeWorkInputs updates the resolved inputs under the caller's
// existing work transaction.
func (s Service) UpdateRuntimeWorkInputs(ctx context.Context, tx *sql.Tx, work RuntimeWork, inputs map[string]contract.Document) error {
	sealed, err := s.SealRuntimeWorkInputs(ctx, tx, work, inputs)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET sealed_inputs=$6
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND action=$5`,
		work.JobID, work.AppID, work.Actor, work.Binding, work.Action, sealed)
	return RequireRuntimeWorkRow(res, err)
}

func (s Service) SealRuntimeWorkInputs(ctx context.Context, tx *sql.Tx, work RuntimeWork, inputs map[string]contract.Document) ([]byte, error) {
	if inputs == nil {
		inputs = map[string]contract.Document{}
	}
	var payload any = inputs
	if work.UpdateConfigBinding != "" || len(work.UpdateConfigSteps) != 0 || work.FileBinding != "" || len(work.FileSteps) != 0 || work.ScriptBinding != "" || len(work.ScriptSteps) != 0 || work.APIBinding != "" || len(work.APISteps) != 0 || work.ResourceBinding != "" || len(work.ResourceSteps) != 0 || work.CatalogBinding != "" || len(work.CatalogSteps) != 0 || work.ProtectedDefaults || work.MinionBinding != "" {
		payload = protectedRuntimeInputs{
			UpdateConfigBinding: work.UpdateConfigBinding, UpdateConfigGraph: work.UpdateConfigGraph, UpdateConfigSteps: work.UpdateConfigSteps,
			FileGraph: work.FileGraph, FileBinding: work.FileBinding, FileApproval: work.FileApproval, FileRules: work.FileRules, FileSteps: work.FileSteps,
			ScriptGraph: work.ScriptGraph, ScriptBinding: work.ScriptBinding, ScriptApproval: work.ScriptApproval, ScriptSteps: work.ScriptSteps,
			APIGraph: work.APIGraph, APIBinding: work.APIBinding, APISteps: work.APISteps,
			ResourceGraph: work.ResourceGraph, ResourceBinding: work.ResourceBinding, ResourceSteps: work.ResourceSteps,
			ProtectedDefaults: work.ProtectedDefaults, Inputs: inputs,
			CatalogBinding: work.CatalogBinding, CatalogSteps: work.CatalogSteps,
			MinionBinding: work.MinionBinding, MinionSteps: work.MinionSteps, MinionOutputs: work.MinionOutputs,
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, contract.ModelError("运行作业输入格式无效")
	}
	key, err := keyring.SelectWorkInputKey(ctx, tx, s.CredentialKey)
	if err != nil {
		return nil, err
	}
	sealed, err := key.Seal(work.InputBinding(), string(raw))
	if err != nil {
		return nil, contract.ModelError("无法保存运行作业输入")
	}
	return sealed, nil
}

func RequireRuntimeWorkRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return contract.ModelError("运行作业输入与作业归属不匹配")
	}
	return err
}

func RuntimeWorkInputMetadata(inputs map[string]contract.Document, mapped map[string]bool) []contract.Document {
	metadata := make([]contract.Document, 0, len(inputs))
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		input := inputs[key]
		param := contract.Document{"key": key, "mapped": mapped[key] || input["mapped"] == true}
		if kind, ok := input["type"].(string); ok {
			param["type"] = kind
		}
		metadata = append(metadata, param)
	}
	return metadata
}
