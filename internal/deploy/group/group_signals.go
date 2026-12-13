package group

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type groupSignalKey struct {
	model, task string
}

type groupControlTask struct {
	job, parent, completedChild *contract.DeploymentJob
	step                        *contract.DeploymentStep
}

func copyDeploymentInputs(input map[string]contract.Document) map[string]contract.Document {
	result := make(map[string]contract.Document, len(input))
	for name, value := range input {
		result[name] = maps.Clone(value)
	}
	return result
}

func applyInputDefaults(job *contract.DeploymentJob, group bool) error {
	for _, requirement := range job.Model.Objects("stepParams") {
		name := requirement.String("name")
		value := prepareDeploymentInput(job, requirement, group)
		if !runconfig.ModelParameterMatches(job.Model, requirement, value) {
			return contract.ModelError(fmt.Sprintf("部署参数 %s 缺失或类型不符", name))
		}
	}
	if group {
		recordControlInputs(job)
	} else {
		params := make([]contract.Document, 0, len(job.Model.Objects("stepParams")))
		for _, requirement := range job.Model.Objects("stepParams") {
			params = append(params, contract.Document{"key": requirement["name"], "type": requirement["type"]})
		}
		job.Job["inputParams"] = params
	}
	return nil
}

func prepareDeploymentInput(job *contract.DeploymentJob, requirement contract.Document, group bool) contract.Document {
	name := requirement.String("name")
	requiredType := requirement.String("type")
	if norm, ok := contract.NormalizeLegacyParamType(requiredType); ok {
		requiredType = norm
	}
	value := job.Inputs[name]
	if value == nil && requirement["value"] != nil {
		value = maps.Clone(requirement)
		job.Inputs[name] = value
	}
	if value["value"] == nil {
		return value
	}
	if requiredType == contract.ParamTypeHosts && value.String("type") != contract.ParamTypeHosts {
		text, isText := value["value"].(string)
		if isText && strings.HasPrefix(strings.TrimSpace(text), "[") {
			// The IaC entry takes a string map. Preserve supplied host
			// objects instead of splitting their JSON at each comma.
			var hosts []contract.Document
			if json.Unmarshal([]byte(text), &hosts) != nil || hosts == nil ||
				slices.ContainsFunc(hosts, func(host contract.Document) bool { return strings.TrimSpace(host.String("hostName")) == "" }) {
				return value
			}
			value["type"], value["value"] = contract.ParamTypeHosts, hosts
		} else if group {
			hosts := []contract.Document{}
			for host := range strings.SplitSeq(value.String("value"), ",") {
				if host = strings.TrimSpace(host); host != "" {
					hosts = append(hosts, contract.Document{"hostName": host})
				}
			}
			value["type"], value["value"] = contract.ParamTypeHosts, hosts
		}
	}
	if requiredType == contract.ParamTypeBoolean {
		rawValType := strings.TrimSpace(value.String("type"))
		valType, valOK := contract.NormalizeLegacyParamType(rawValType)
		if rawValType == "" || (valOK && valType == contract.ParamTypeBoolean) {
			boolVal, provided, ok := contract.ParseStrictBoolValue(value["value"])
			if !provided {
				value["value"] = nil
			} else if ok {
				value["type"], value["value"] = contract.ParamTypeBoolean, boolVal
			}
		}
	}
	if value.String("type") == "" {
		value["type"] = requiredType
	}
	return value
}

// A queued child uses current inherited inputs when its parent releases it.
// Keep its defaults available without requiring future mapped values now.
func seedRuntimeGroupChildren(job *contract.DeploymentJob) {
	for _, st := range job.Steps {
		child := st.Child
		if child == nil {
			continue
		}
		child.Inputs = copyDeploymentInputs(job.Inputs)
		for _, requirement := range child.Model.Objects("stepParams") {
			prepareDeploymentInput(child, requirement, true)
		}
		seedRuntimeGroupChildren(child)
	}
}

func recordControlInputs(job *contract.DeploymentJob) {
	params := []contract.Document{}
	for _, name := range slices.Sorted(maps.Keys(job.Inputs)) {
		param := contract.Document{"key": name, "type": job.Inputs[name]["type"]}
		if job.Mapped[name] {
			param["mapped"] = true
		}
		params = append(params, param)
	}
	job.Job["inputParams"] = params
}

func ResolveGroupSignals(jobs []*contract.DeploymentJob) error {
	starts := map[groupSignalKey][]*contract.DeploymentJob{}
	byModel := make(map[string][]*contract.DeploymentJob)
	var flatten func(*contract.DeploymentJob, *contract.DeploymentJob, *[]groupControlTask)
	flatten = func(job, parent *contract.DeploymentJob, lane *[]groupControlTask) {
		modelID := job.Model.String("amId")
		byModel[modelID] = append(byModel[modelID], job)
		if job.Job != nil && parent != nil {
			*lane = append(*lane, groupControlTask{job: job, parent: parent})
		}
		for i := range job.Steps {
			st := &job.Steps[i]
			if st.Child != nil {
				flatten(st.Child, job, lane)
				*lane = append(*lane, groupControlTask{job: job, completedChild: st.Child})
				continue
			}
			*lane = append(*lane, groupControlTask{job: job, step: st})
			if st.Point.String("stepType") == "startStep" && st.Point["disable"] != true {
				key := groupSignalKey{job.Model.String("amId"), st.Point.String("stepName")}
				starts[key] = append(starts[key], job)
			}
		}
	}
	lanes := make([][]groupControlTask, len(jobs))
	remaining := 0
	for i, job := range jobs {
		if job.Job != nil && !job.Recovery {
			if err := applyInputDefaults(job, true); err != nil {
				return err
			}
		}
		flatten(job, nil, &lanes[i])
		remaining += len(lanes[i])
	}
	for _, sources := range byModel {
		slices.SortStableFunc(sources, func(a, b *contract.DeploymentJob) int {
			return strings.Compare(b.Job.String("createDate"), a.Job.String("createDate"))
		})
	}
	emitted := map[groupSignalKey]int{}
	for remaining > 0 {
		before := remaining
		for i, lane := range lanes {
			for len(lane) > 0 {
				task := lane[0]
				ready, err := task.advance(starts, emitted, byModel)
				if err != nil {
					return err
				}
				if !ready {
					break
				}
				lane = lane[1:]
				remaining--
			}
			lanes[i] = lane
		}
		if remaining == before {
			return contract.ModelError("运行组等待步骤存在循环依赖")
		}
	}
	return nil
}

func (task groupControlTask) advance(starts map[groupSignalKey][]*contract.DeploymentJob, emitted map[groupSignalKey]int, byModel map[string][]*contract.DeploymentJob) (bool, error) {
	job, st := task.job, task.step
	if child := task.completedChild; child != nil {
		maps.Copy(job.Inputs, child.Inputs)
		if len(child.Mapped) != 0 {
			if job.Mapped == nil {
				job.Mapped = map[string]bool{}
			}
			maps.Copy(job.Mapped, child.Mapped)
			recordControlInputs(job)
		}
		return true, nil
	}
	if st == nil {
		if job.Recovery {
			return true, nil
		}
		if task.parent != nil {
			job.Inputs = copyDeploymentInputs(task.parent.Inputs)
		}
		return true, applyInputDefaults(job, true)
	}
	point := st.Point
	if point["disable"] == true {
		return true, nil
	}
	switch point.String("stepType") {
	case "sleepStep":
		if st.Task.String("status") == "success" {
			return true, nil
		}
		related := runconfig.ReferencedControlModels(point.String("skip"), job.Model)
		var err error
		st.Skip, err = runconfig.ResolveControlSkip(point, job.Inputs, related, byModel)
		if err != nil {
			return false, err
		}
		if st.Skip {
			return true, nil
		}
		key := groupSignalKey{point.String("startAmId"), point.String("startName")}
		sources := starts[key]
		if len(sources) == 0 {
			return false, contract.ModelError(fmt.Sprintf("运行组等待的启动步骤不可用：%s", key.task))
		}
		if emitted[key] != len(sources) {
			return false, nil
		}
		if err := mapWaitingOutputs(job, point, byModel[key.model]); err != nil {
			return false, err
		}
		st.Message = "获取启动信号"
	case "startStep":
		key := groupSignalKey{job.Model.String("amId"), point.String("stepName")}
		emitted[key]++
	}
	return true, nil
}

func mapWaitingOutputs(job *contract.DeploymentJob, point contract.Document, sources []*contract.DeploymentJob) error {
	mappings := map[string]string{}
	for _, mapping := range point.Objects("dependList") {
		source, target := mapping.String("dependKey"), mapping.String("mappingKey")
		if source == "" || target == "" {
			return contract.ModelError("等待步骤参数映射缺少来源或目标")
		}
		mappings[target] = source
	}
	for _, target := range slices.Sorted(maps.Keys(mappings)) {
		source := mappings[target]
		var value contract.Document
		var hosts []contract.Document
		for _, producer := range sources {
			input := producer.Inputs[source]
			if _, present := input["value"]; !present {
				continue
			}
			if input.String("type") == "hosts" {
				current, err := runconfig.ControlHosts(input)
				if err != nil {
					return err
				}
				if value != nil && hosts == nil {
					hosts, err = runconfig.ControlHosts(value)
					if err != nil {
						return err
					}
				}
				hosts = mergeMappedHosts(current, hosts)
			} else {
				hosts = nil
			}
			value = input
		}
		if value == nil {
			continue
		}
		next := maps.Clone(value)
		next["key"], next["name"] = target, target
		if value.String("type") == "hosts" {
			next["value"] = hosts
		}
		if job.Mapped == nil {
			job.Mapped = map[string]bool{}
		}
		job.Inputs[target], job.Mapped[target] = next, true
	}
	recordControlInputs(job)
	return nil
}

// Match DeployUtils ordering and keep the last occurrence in each merge.
func mergeMappedHosts(current, previous []contract.Document) []contract.Document {
	result := []contract.Document{}
	position := map[string]int{}
	for _, entries := range [][]contract.Document{current, previous} {
		for _, host := range entries {
			name := host.String("hostName")
			if name == "" {
				continue
			}
			if index, exists := position[name]; exists {
				result[index] = host
			} else {
				position[name] = len(result)
				result = append(result, host)
			}
		}
	}
	return result
}
