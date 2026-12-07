package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"liveops/internal/legacyobject"
)

const RuntimeWorkSchema = `CREATE TABLE liveops_appmodel_runtime_work (
 job_id text PRIMARY KEY,
 family text NOT NULL DEFAULT 'dp_appmodel_job_t' CHECK (family='dp_appmodel_job_t'),
 app_id text NOT NULL, actor text NOT NULL, binding text NOT NULL, action text NOT NULL,
 sealed_inputs bytea NOT NULL,
 pending_task text, pending_item integer, pending_attempt text, pending_request bytea,
 CHECK (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=0 OR
   (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=4 AND pending_task<>'' AND pending_item>=0 AND pending_attempt<>'' AND octet_length(pending_request)>0)),
 FOREIGN KEY (family,job_id) REFERENCES liveops_deployment_doc(family,id) ON DELETE CASCADE
);`

type runtimeWork struct {
	updateConfigBinding, updateConfigGraph string
	updateConfigSteps                      map[string]admittedModelUpdateConfig
	fileBinding, fileApproval              string
	fileRules                              map[string]string
	fileSteps                              map[string]modelFileStep
	fileGraph                              string
	scriptBinding, scriptApproval          string
	scriptGraph                            string
	scriptSteps                            map[string]modelScriptStep
	apiBinding, apiGraph                   string
	apiSteps                               map[string]modelSendAPIStep
	resourceBinding, resourceGraph         string
	resourceSteps                          map[string]modelResourceStep
	catalogBinding                         string
	catalogSteps                           map[string]catalogStep
	ecsBinding, ecsGraph                   string
	ecsTargets, ecsOutputs                 map[string]string
	eksBinding, eksGraph                   string
	eksTargets, eksOutputs                 map[string]string
	componentBinding, componentGraph       string
	componentTargets                       map[string]string
	ecrBinding, ecrGraph                   string
	ecrOutputs                             map[string]ecrOutput
	xacBinding                             string
	xacOutputs                             map[string]string
	basementBinding                        string
	basementSteps                          map[string]admittedBasementStep
	basementOutputs                        map[string][]document
	minionBinding                          string
	minionSteps                            map[string]admittedInstallStep
	minionOutputs                          map[string]verifiedInstallHost
	modelEC2Binding                        string
	modelEC2Steps                          map[string]runtimeModelEC2Step
	jobID, appID, actor, binding, action   string
	inputs                                 map[string]document
	masterBinding                          string
	masterSteps                            map[string]admittedMasterStep
	stackBinding                           string
	stackSteps                             map[string]admittedStackStep
	elbCreateBinding                       string
	elbCreateSteps                         map[string]runtimeELBCreateStep
	protectedDefaults                      bool
	pendingTask, pendingAttempt            sql.NullString
	pendingItem                            sql.NullInt64
	pendingRequest                         []byte
}

// Retain each driver’s domain so earlier sealed work still verifies. Both the
// owned parent relationship and the ordered task IDs belong to the admission.
func deploymentGraphBinding(domain string, job document, steps []document) string {
	fields := []string{domain, job.string("jobId"), job.string("appId"), job.string("amId"), job.string("parentId"), job.string("groupId"), job.string("createBy")}
	for _, r := range steps {
		fields = append(fields, r.string("taskType"), r.string("taskId"))
	}
	return resourceNetworkID(fields...)
}

func (work runtimeWork) inputBinding() string {
	return strings.Join([]string{"appmodel-runtime-inputs-v1", work.jobID, work.appID, work.actor, work.binding, work.action}, "\x00")
}

func (work runtimeWork) requestBinding(taskID string, item int, attempt string) string {
	return strings.Join([]string{"appmodel-runtime-request-v1", work.jobID, work.appID, work.actor, work.binding, work.action,
		taskID, strconv.Itoa(item), attempt}, "\x00")
}

// Create only for a job written by the local admission transaction. Matching
// the document's owner keeps the stored binding associated with that job.
func (s service) createRuntimeWork(ctx context.Context, tx *sql.Tx, work runtimeWork) error {
	if work.jobID == "" || work.appID == "" || work.actor == "" || work.binding == "" || work.action == "" {
		return modelError("运行作业缺少所属应用、执行账号、提供方或业务操作")
	}
	sealed, err := s.sealRuntimeWorkInputs(ctx, tx, work, work.inputs)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO liveops_appmodel_runtime_work(job_id,app_id,actor,binding,action,sealed_inputs)
 SELECT d.id,$2,$3,$4,$5,$6 FROM liveops_deployment_doc d
 WHERE d.family='dp_appmodel_job_t' AND d.id=$1 AND d.payload->>'appId'=$2 AND d.payload->>'createBy'=$3`,
		work.jobID, work.appID, work.actor, work.binding, work.action, sealed)
	return requireRuntimeWorkRow(res, err)
}

// Read returns a clean miss for historical jobs without a private work row.
// A row with a different owner or unreadable inputs is an error.
func (s service) readRuntimeWork(ctx context.Context, tx *sql.Tx, jobID, appID string) (runtimeWork, bool, error) {
	work := runtimeWork{jobID: jobID}
	var sealed []byte
	err := tx.QueryRowContext(ctx, `SELECT app_id,actor,binding,action,sealed_inputs,pending_task,pending_item,pending_attempt,pending_request
 FROM liveops_appmodel_runtime_work WHERE job_id=$1`, jobID).Scan(&work.appID, &work.actor, &work.binding, &work.action,
		&sealed, &work.pendingTask, &work.pendingItem, &work.pendingAttempt, &work.pendingRequest)
	if errors.Is(err, sql.ErrNoRows) {
		return runtimeWork{}, false, nil
	}
	if err != nil {
		return runtimeWork{}, false, err
	}
	if work.appID != appID {
		return runtimeWork{}, true, modelError("运行作业输入不属于当前应用")
	}
	raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.inputBinding(), sealed)
	if err != nil {
		return runtimeWork{}, true, modelError("无法读取运行作业输入")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&work.inputs); err != nil {
		decoder = json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var envelope protectedRuntimeInputs
		if err := decoder.Decode(&envelope); err != nil || !envelope.ProtectedDefaults && envelope.MasterBinding == "" && envelope.StackBinding == "" && envelope.ELBCreateBinding == "" && envelope.ModelEC2Binding == "" && envelope.UpdateConfigBinding == "" && len(envelope.UpdateConfigSteps) == 0 && envelope.FileBinding == "" && len(envelope.FileSteps) == 0 && envelope.ScriptBinding == "" && len(envelope.ScriptSteps) == 0 && envelope.APIBinding == "" && len(envelope.APISteps) == 0 && envelope.ResourceBinding == "" && len(envelope.ResourceSteps) == 0 && envelope.MinionBinding == "" && envelope.BasementBinding == "" && envelope.XACBinding == "" && envelope.ECSBinding == "" && envelope.EKSBinding == "" && envelope.ComponentBinding == "" && envelope.ECRBinding == "" && envelope.CatalogBinding == "" && len(envelope.CatalogSteps) == 0 {
			return runtimeWork{}, true, modelError("运行作业输入格式无效")
		}
		work.updateConfigBinding, work.updateConfigGraph, work.updateConfigSteps = envelope.UpdateConfigBinding, envelope.UpdateConfigGraph, envelope.UpdateConfigSteps
		work.fileGraph = envelope.FileGraph
		work.fileBinding, work.fileApproval, work.fileRules, work.fileSteps = envelope.FileBinding, envelope.FileApproval, envelope.FileRules, envelope.FileSteps
		work.scriptGraph, work.scriptBinding, work.scriptApproval, work.scriptSteps = envelope.ScriptGraph, envelope.ScriptBinding, envelope.ScriptApproval, envelope.ScriptSteps
		work.apiGraph, work.apiBinding, work.apiSteps = envelope.APIGraph, envelope.APIBinding, envelope.APISteps
		work.resourceGraph, work.resourceBinding, work.resourceSteps = envelope.ResourceGraph, envelope.ResourceBinding, envelope.ResourceSteps
		work.catalogBinding, work.catalogSteps = envelope.CatalogBinding, envelope.CatalogSteps
		work.inputs, work.protectedDefaults = envelope.Inputs, envelope.ProtectedDefaults
		work.masterBinding, work.masterSteps = envelope.MasterBinding, envelope.MasterSteps
		work.ecsBinding, work.ecsGraph, work.ecsTargets, work.ecsOutputs = envelope.ECSBinding, envelope.ECSGraph, envelope.ECSTargets, envelope.ECSOutputs
		work.eksBinding, work.eksGraph, work.eksTargets, work.eksOutputs = envelope.EKSBinding, envelope.EKSGraph, envelope.EKSTargets, envelope.EKSOutputs
		work.componentBinding, work.componentGraph, work.componentTargets = envelope.ComponentBinding, envelope.ComponentGraph, envelope.ComponentTargets
		work.ecrBinding, work.ecrGraph, work.ecrOutputs = envelope.ECRBinding, envelope.ECRGraph, envelope.ECROutputs
		work.xacBinding, work.xacOutputs = envelope.XACBinding, envelope.XACOutputs
		work.stackBinding, work.stackSteps = envelope.StackBinding, envelope.StackSteps
		work.elbCreateBinding, work.elbCreateSteps = envelope.ELBCreateBinding, envelope.ELBCreateSteps
		work.modelEC2Binding, work.modelEC2Steps = envelope.ModelEC2Binding, envelope.ModelEC2Steps
		work.minionBinding, work.minionSteps, work.minionOutputs = envelope.MinionBinding, envelope.MinionSteps, envelope.MinionOutputs
		work.basementBinding, work.basementSteps, work.basementOutputs = envelope.BasementBinding, envelope.BasementSteps, envelope.BasementOutputs
	}
	if work.inputs == nil {
		return runtimeWork{}, true, modelError("运行作业输入格式无效")
	}
	return work, true, nil
}

// Stored only inside the authenticated private input blob, never taken from
// a user's supplied parameter fields. The v79 map decoder fails closed on it.
type protectedRuntimeInputs struct {
	ECSBinding          string                               `json:"ecsBinding,omitempty"`
	ECSGraph            string                               `json:"ecsGraph,omitempty"`
	ECSTargets          map[string]string                    `json:"ecsTargets,omitempty"`
	ECSOutputs          map[string]string                    `json:"ecsOutputs,omitempty"`
	EKSBinding          string                               `json:"eksBinding,omitempty"`
	EKSGraph            string                               `json:"eksGraph,omitempty"`
	EKSTargets          map[string]string                    `json:"eksTargets,omitempty"`
	EKSOutputs          map[string]string                    `json:"eksOutputs,omitempty"`
	ComponentBinding    string                               `json:"componentBinding,omitempty"`
	ComponentGraph      string                               `json:"componentGraph,omitempty"`
	ComponentTargets    map[string]string                    `json:"componentTargets,omitempty"`
	UpdateConfigBinding string                               `json:"updateConfigBinding,omitempty"`
	UpdateConfigGraph   string                               `json:"updateConfigGraph,omitempty"`
	UpdateConfigSteps   map[string]admittedModelUpdateConfig `json:"updateConfigSteps,omitempty"`
	FileGraph           string                               `json:"fileGraph,omitempty"`
	FileBinding         string                               `json:"fileBinding,omitempty"`
	FileApproval        string                               `json:"fileApproval,omitempty"`
	FileRules           map[string]string                    `json:"fileRules,omitempty"`
	FileSteps           map[string]modelFileStep             `json:"fileSteps,omitempty"`
	ScriptGraph         string                               `json:"scriptGraph,omitempty"`
	ScriptBinding       string                               `json:"scriptBinding,omitempty"`
	ScriptApproval      string                               `json:"scriptApproval,omitempty"`
	ScriptSteps         map[string]modelScriptStep           `json:"scriptSteps,omitempty"`
	APIGraph            string                               `json:"apiGraph,omitempty"`
	APIBinding          string                               `json:"apiBinding,omitempty"`
	APISteps            map[string]modelSendAPIStep          `json:"apiSteps,omitempty"`
	ResourceGraph       string                               `json:"resourceGraph,omitempty"`
	ResourceBinding     string                               `json:"resourceBinding,omitempty"`
	ResourceSteps       map[string]modelResourceStep         `json:"resourceSteps,omitempty"`
	CatalogBinding      string                               `json:"catalogBinding,omitempty"`
	CatalogSteps        map[string]catalogStep               `json:"catalogSteps,omitempty"`
	ECRBinding          string                               `json:"ecrBinding,omitempty"`
	ECRGraph            string                               `json:"ecrGraph,omitempty"`
	ECROutputs          map[string]ecrOutput                 `json:"ecrOutputs,omitempty"`
	XACBinding          string                               `json:"xacBinding,omitempty"`
	XACOutputs          map[string]string                    `json:"xacOutputs,omitempty"`
	BasementBinding     string                               `json:"basementBinding,omitempty"`
	BasementSteps       map[string]admittedBasementStep      `json:"basementSteps,omitempty"`
	BasementOutputs     map[string][]document                `json:"basementOutputs,omitempty"`
	MinionOutputs       map[string]verifiedInstallHost       `json:"minionOutputs,omitempty"`
	MinionBinding       string                               `json:"minionBinding,omitempty"`
	MinionSteps         map[string]admittedInstallStep       `json:"minionSteps,omitempty"`
	ModelEC2Binding     string                               `json:"modelEC2Binding,omitempty"`
	ModelEC2Steps       map[string]runtimeModelEC2Step       `json:"modelEC2Steps,omitempty"`
	ELBCreateBinding    string                               `json:"elbCreateBinding,omitempty"`
	ELBCreateSteps      map[string]runtimeELBCreateStep      `json:"elbCreateSteps,omitempty"`
	MasterBinding       string                               `json:"masterBinding,omitempty"`
	MasterSteps         map[string]admittedMasterStep        `json:"masterSteps,omitempty"`
	StackBinding        string                               `json:"stackBinding,omitempty"`
	StackSteps          map[string]admittedStackStep         `json:"stackSteps,omitempty"`
	ProtectedDefaults   bool                                 `json:"protectedDefaults"`
	Inputs              map[string]document                  `json:"inputs"`
}

// Update the resolved inputs under the caller's existing work transaction.
func (s service) updateRuntimeWorkInputs(ctx context.Context, tx *sql.Tx, work runtimeWork, inputs map[string]document) error {
	sealed, err := s.sealRuntimeWorkInputs(ctx, tx, work, inputs)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_runtime_work SET sealed_inputs=$6
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND action=$5`,
		work.jobID, work.appID, work.actor, work.binding, work.action, sealed)
	return requireRuntimeWorkRow(res, err)
}

func (s service) sealRuntimeWorkInputs(ctx context.Context, tx *sql.Tx, work runtimeWork, inputs map[string]document) ([]byte, error) {
	if inputs == nil {
		inputs = map[string]document{}
	}
	var payload any = inputs
	if work.updateConfigBinding != "" || len(work.updateConfigSteps) != 0 || work.fileBinding != "" || len(work.fileSteps) != 0 || work.scriptBinding != "" || len(work.scriptSteps) != 0 || work.apiBinding != "" || len(work.apiSteps) != 0 || work.resourceBinding != "" || len(work.resourceSteps) != 0 || work.catalogBinding != "" || len(work.catalogSteps) != 0 || work.protectedDefaults || work.masterBinding != "" || work.stackBinding != "" || work.elbCreateBinding != "" || work.modelEC2Binding != "" || work.minionBinding != "" || work.basementBinding != "" || work.xacBinding != "" || work.ecrBinding != "" || work.componentBinding != "" || work.eksBinding != "" || work.ecsBinding != "" {
		payload = protectedRuntimeInputs{UpdateConfigBinding: work.updateConfigBinding, UpdateConfigGraph: work.updateConfigGraph, UpdateConfigSteps: work.updateConfigSteps, FileGraph: work.fileGraph, FileBinding: work.fileBinding, FileApproval: work.fileApproval, FileRules: work.fileRules, FileSteps: work.fileSteps, ScriptGraph: work.scriptGraph, ScriptBinding: work.scriptBinding, ScriptApproval: work.scriptApproval, ScriptSteps: work.scriptSteps, APIGraph: work.apiGraph, APIBinding: work.apiBinding, APISteps: work.apiSteps, ResourceGraph: work.resourceGraph, ResourceBinding: work.resourceBinding, ResourceSteps: work.resourceSteps, ProtectedDefaults: work.protectedDefaults, Inputs: inputs,
			CatalogBinding: work.catalogBinding, CatalogSteps: work.catalogSteps,
			ECSBinding: work.ecsBinding, ECSGraph: work.ecsGraph, ECSTargets: work.ecsTargets, ECSOutputs: work.ecsOutputs,
			EKSBinding: work.eksBinding, EKSGraph: work.eksGraph, EKSTargets: work.eksTargets, EKSOutputs: work.eksOutputs,
			ComponentBinding: work.componentBinding, ComponentGraph: work.componentGraph, ComponentTargets: work.componentTargets,
			ECRBinding: work.ecrBinding, ECRGraph: work.ecrGraph, ECROutputs: work.ecrOutputs,
			BasementBinding: work.basementBinding, BasementSteps: work.basementSteps, BasementOutputs: work.basementOutputs,
			MasterBinding: work.masterBinding, MasterSteps: work.masterSteps, StackBinding: work.stackBinding, StackSteps: work.stackSteps, XACBinding: work.xacBinding, XACOutputs: work.xacOutputs,
			ELBCreateBinding: work.elbCreateBinding, ELBCreateSteps: work.elbCreateSteps,
			ModelEC2Binding: work.modelEC2Binding, ModelEC2Steps: work.modelEC2Steps, MinionBinding: work.minionBinding, MinionSteps: work.minionSteps, MinionOutputs: work.minionOutputs}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, modelError("运行作业输入格式无效")
	}
	key, err := legacyobject.SelectWorkInputKey(ctx, tx, s.credentialKey)
	if err != nil {
		return nil, err
	}
	sealed, err := key.Seal(work.inputBinding(), string(raw))
	if err != nil {
		return nil, modelError("无法保存运行作业输入")
	}
	return sealed, nil
}

func requireRuntimeWorkRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return modelError("运行作业输入与作业归属不匹配")
	}
	return err
}

func runtimeWorkInputMetadata(inputs map[string]document, mapped map[string]bool) []document {
	metadata := make([]document, 0, len(inputs))
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		input := inputs[key]
		param := document{"key": key, "mapped": mapped[key] || input["mapped"] == true}
		if kind, ok := input["type"].(string); ok {
			param["type"] = kind
		}
		metadata = append(metadata, param)
	}
	return metadata
}
