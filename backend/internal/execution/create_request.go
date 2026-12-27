package execution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"hiops/internal/httpx"
)

// ExecutionCreateRequest exposes only operator-supplied input. Neither
// principal identity nor the template service's preparation flags are input.
type ExecutionCreateRequest struct {
	ConfirmEnvironment string                `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行须填写当前环境名称"`
	Kind               string                `json:"kind" label:"执行类型" required:"true" minLength:"1"`
	Name               string                `json:"name,omitempty" label:"执行名称"`
	ServiceName        string                `json:"serviceName,omitempty" label:"服务名称"`
	SourceRef          string                `json:"sourceRef,omitempty" label:"来源引用"`
	ParentRunID        string                `json:"parentRunId,omitempty" label:"父运行编号"`
	IdempotencyKey     string                `json:"idempotencyKey,omitempty" label:"幂等键" desc:"省略时使用请求头 Idempotency-Key"`
	Policy             RunPolicy             `json:"policy,omitempty" label:"运行策略"`
	Inputs             json.RawMessage       `json:"inputs,omitempty" label:"运行输入"`
	Steps              []ExecutionCreateStep `json:"steps" label:"执行步骤" required:"true" desc:"至少一个步骤，依赖关系不可成环"`
}

type ExecutionCreateStep struct {
	Key          string                    `json:"stepKey" label:"步骤键" required:"true" minLength:"1" desc:"同一运行内唯一"`
	Name         string                    `json:"name,omitempty" label:"步骤名称"`
	ExecutorType string                    `json:"executorType" label:"步骤执行器类型" required:"true" minLength:"1" desc:"须为已登记且允许直接提交的执行器"`
	DependsOn    []string                  `json:"dependsOn,omitempty" label:"依赖步骤键"`
	Input        json.RawMessage           `json:"input,omitempty" label:"步骤输入"`
	Policy       ExecutionCreateStepPolicy `json:"policy,omitempty" label:"步骤策略"`
}

// Give the public creation schema a stable name independently of other
// routes that reflect the kernel's StepPolicy.
type ExecutionCreateStepPolicy StepPolicy

func decodeExecution(w http.ResponseWriter, r *http.Request) (CreateRunRequest, string, bool) {
	// Older clients send these three strings. Continue accepting and ignoring
	// them, while rejecting unknown fields including all preparation flags.
	var body struct {
		ExecutionCreateRequest
		EnvID     string `json:"envId"`
		Actor     string `json:"actor"`
		ActorType string `json:"actorType"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		httpx.Fail(w, 400, "请求内容无效")
		return CreateRunRequest{}, "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&body); err != nil {
		if bad, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			httpx.FailField(w, executionTypeField(raw, bad), "字段类型无效")
		} else {
			httpx.Fail(w, 400, "请求内容无效")
		}
		return CreateRunRequest{}, "", false
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		httpx.Fail(w, 400, "请求包含额外内容")
		return CreateRunRequest{}, "", false
	}
	req := CreateRunRequest{Kind: body.Kind, Name: body.Name, ServiceName: body.ServiceName, SourceRef: body.SourceRef, ParentRunID: body.ParentRunID,
		IdempotencyKey: body.IdempotencyKey, Policy: body.Policy, Inputs: body.Inputs, Steps: make([]StepSpec, len(body.Steps))}
	for j, s := range body.Steps {
		req.Steps[j] = StepSpec{Key: s.Key, Name: s.Name, ExecutorType: s.ExecutorType, DependsOn: s.DependsOn, Input: s.Input, Policy: StepPolicy(s.Policy)}
	}
	return req, body.ConfirmEnvironment, true
}

// encoding/json omits array indices from UnmarshalTypeError.Field. Recover
// them only on the failure path, without echoing values or decoder errors.
func executionTypeField(raw []byte, bad *json.UnmarshalTypeError) string {
	field := httpx.JSONTypeField(new(ExecutionCreateRequest), &json.UnmarshalTypeError{Field: strings.TrimPrefix(bad.Field, "ExecutionCreateRequest.")})
	if field == "" {
		return "body"
	}
	var input struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if !strings.HasPrefix(field, "steps") || json.Unmarshal(raw, &input) != nil {
		return field
	}
	for j, row := range input.Steps {
		err := json.Unmarshal(row, new(ExecutionCreateStep))
		if t, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			path := fmt.Sprintf("steps[%d]", j)
			inner := httpx.JSONTypeField(new(ExecutionCreateStep), t)
			if inner != "" {
				path += "." + inner
			}
			if inner == "dependsOn" {
				var deps struct {
					Keys []json.RawMessage `json:"dependsOn"`
				}
				if json.Unmarshal(row, &deps) == nil {
					for k, key := range deps.Keys {
						if json.Unmarshal(key, new(string)) != nil {
							return fmt.Sprintf("%s[%d]", path, k)
						}
					}
				}
			}
			return path
		}
	}
	return field
}
