package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type groupSignalKey struct {
	model, task string
}

type groupControlTask struct {
	job, parent, completedChild *deploymentJob
	step                        *deploymentStep
}

func copyDeploymentInputs(input map[string]document) map[string]document {
	result := make(map[string]document, len(input))
	for name, value := range input {
		result[name] = maps.Clone(value)
	}
	return result
}

func (job *deploymentJob) applyInputDefaults(group bool) error {
	for _, requirement := range job.model.objects("stepParams") {
		name := requirement.string("name")
		value := job.prepareDeploymentInput(requirement, group)
		if !modelParameterMatches(job.model, requirement, value) {
			return modelError(fmt.Sprintf("部署参数 %s 缺失或类型不符", name))
		}
	}
	if group {
		job.recordControlInputs()
	} else {
		params := make([]document, 0, len(job.model.objects("stepParams")))
		for _, requirement := range job.model.objects("stepParams") {
			params = append(params, document{"key": requirement["name"], "type": requirement["type"]})
		}
		job.job["inputParams"] = params
	}
	return nil
}

func (job *deploymentJob) prepareDeploymentInput(requirement document, group bool) document {
	name, requiredType := requirement.string("name"), requirement.string("type")
	value := job.inputs[name]
	if value == nil && requirement["value"] != nil {
		value = maps.Clone(requirement)
		job.inputs[name] = value
	}
	if value["value"] == nil {
		return value
	}
	if requiredType == "hosts" && value.string("type") != "hosts" {
		text, isText := value["value"].(string)
		if isText && strings.HasPrefix(strings.TrimSpace(text), "[") {
			// The IaC entry takes a string map. Preserve supplied host
			// objects instead of splitting their JSON at each comma.
			var hosts []document
			if json.Unmarshal([]byte(text), &hosts) != nil || hosts == nil ||
				slices.ContainsFunc(hosts, func(host document) bool { return strings.TrimSpace(host.string("hostName")) == "" }) {
				return value
			}
			value["type"], value["value"] = "hosts", hosts
		} else if group {
			hosts := []document{}
			for host := range strings.SplitSeq(value.string("value"), ",") {
				if host = strings.TrimSpace(host); host != "" {
					hosts = append(hosts, document{"hostName": host})
				}
			}
			value["type"], value["value"] = "hosts", hosts
		}
	}
	if value.string("type") == "" {
		value["type"] = requiredType
	}
	return value
}

// A queued child uses current inherited inputs when its parent releases it.
// Keep its defaults available without requiring future mapped values now.
func (job *deploymentJob) seedRuntimeGroupChildren() {
	for _, step := range job.steps {
		child := step.child
		if child == nil {
			continue
		}
		child.inputs = copyDeploymentInputs(job.inputs)
		for _, requirement := range child.model.objects("stepParams") {
			child.prepareDeploymentInput(requirement, true)
		}
		child.seedRuntimeGroupChildren()
	}
}

func (job *deploymentJob) recordControlInputs() {
	params := []document{}
	for _, name := range slices.Sorted(maps.Keys(job.inputs)) {
		param := document{"key": name, "type": job.inputs[name]["type"]}
		if job.mapped[name] {
			param["mapped"] = true
		}
		params = append(params, param)
	}
	job.job["inputParams"] = params
}

func resolveGroupSignals(jobs []*deploymentJob) error {
	starts := map[groupSignalKey][]*deploymentJob{}
	byModel := make(map[string][]*deploymentJob)
	var flatten func(*deploymentJob, *deploymentJob, *[]groupControlTask)
	flatten = func(job, parent *deploymentJob, lane *[]groupControlTask) {
		model := job.model.string("amId")
		byModel[model] = append(byModel[model], job)
		if job.job != nil && parent != nil {
			*lane = append(*lane, groupControlTask{job: job, parent: parent})
		}
		for i := range job.steps {
			step := &job.steps[i]
			if step.child != nil {
				flatten(step.child, job, lane)
				*lane = append(*lane, groupControlTask{job: job, completedChild: step.child})
				continue
			}
			*lane = append(*lane, groupControlTask{job: job, step: step})
			if step.point.string("stepType") == "startStep" && step.point["disable"] != true {
				key := groupSignalKey{job.model.string("amId"), step.point.string("stepName")}
				starts[key] = append(starts[key], job)
			}
		}
	}
	lanes := make([][]groupControlTask, len(jobs))
	remaining := 0
	for i, job := range jobs {
		if job.job != nil && !job.recovery {
			if err := job.applyInputDefaults(true); err != nil {
				return err
			}
		}
		flatten(job, nil, &lanes[i])
		remaining += len(lanes[i])
	}
	for _, sources := range byModel {
		slices.SortStableFunc(sources, func(a, b *deploymentJob) int {
			return strings.Compare(b.job.string("createDate"), a.job.string("createDate"))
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
			return modelError("运行组等待步骤存在循环依赖")
		}
	}
	return nil
}

func (task groupControlTask) advance(starts map[groupSignalKey][]*deploymentJob, emitted map[groupSignalKey]int, byModel map[string][]*deploymentJob) (bool, error) {
	job, step := task.job, task.step
	if child := task.completedChild; child != nil {
		maps.Copy(job.inputs, child.inputs)
		if len(child.mapped) != 0 {
			if job.mapped == nil {
				job.mapped = map[string]bool{}
			}
			maps.Copy(job.mapped, child.mapped)
			job.recordControlInputs()
		}
		return true, nil
	}
	if step == nil {
		if job.recovery {
			return true, nil
		}
		if task.parent != nil {
			job.inputs = copyDeploymentInputs(task.parent.inputs)
		}
		return true, job.applyInputDefaults(true)
	}
	point := step.point
	if point["disable"] == true {
		return true, nil
	}
	switch point.string("stepType") {
	case "sleepStep":
		if step.task.string("status") == "success" {
			return true, nil
		}
		related := referencedControlModels(point.string("skip"), job.model)
		var err error
		step.skip, err = resolveControlSkip(point, job.inputs, related, byModel)
		if err != nil {
			return false, err
		}
		if step.skip {
			return true, nil
		}
		key := groupSignalKey{point.string("startAmId"), point.string("startName")}
		sources := starts[key]
		if len(sources) == 0 {
			return false, modelError(fmt.Sprintf("运行组等待的启动步骤不可用：%s", key.task))
		}
		if emitted[key] != len(sources) {
			return false, nil
		}
		if err := job.mapWaitingOutputs(point, byModel[key.model]); err != nil {
			return false, err
		}
		step.message = "获取启动信号"
	case "startStep":
		key := groupSignalKey{job.model.string("amId"), point.string("stepName")}
		emitted[key]++
	}
	return true, nil
}

func (job *deploymentJob) mapWaitingOutputs(point document, sources []*deploymentJob) error {
	mappings := map[string]string{}
	for _, mapping := range point.objects("dependList") {
		source, target := mapping.string("dependKey"), mapping.string("mappingKey")
		if source == "" || target == "" {
			return modelError("等待步骤参数映射缺少来源或目标")
		}
		mappings[target] = source
	}
	for _, target := range slices.Sorted(maps.Keys(mappings)) {
		source := mappings[target]
		var value document
		var hosts []document
		for _, producer := range sources {
			input := producer.inputs[source]
			if _, present := input["value"]; !present {
				continue
			}
			if input.string("type") == "hosts" {
				current, err := controlHosts(input)
				if err != nil {
					return err
				}
				if value != nil && hosts == nil {
					hosts, err = controlHosts(value)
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
		if value.string("type") == "hosts" {
			next["value"] = hosts
		}
		if job.mapped == nil {
			job.mapped = map[string]bool{}
		}
		job.inputs[target], job.mapped[target] = next, true
	}
	job.recordControlInputs()
	return nil
}

// Match DeployUtils ordering and keep the last occurrence in each merge.
func mergeMappedHosts(current, previous []document) []document {
	result := []document{}
	position := map[string]int{}
	for _, entries := range [][]document{current, previous} {
		for _, host := range entries {
			name := host.string("hostName")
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
