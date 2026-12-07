package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Normal fields allow embedded scalar references. A host projection occupies
// the entire field, as in the original deployment template grammar.
var controlVariable = regexp.MustCompile(`\$\{([\w.-]+)\}|\A\$\{([\w.-]+)\[((?:\d[\s,;])*\d?|[\s,;]?)\](?:\[(\w+)\])?\}\z`)

func referencedControlModels(skip string, model document) []string {
	var result []string
	declared, _ := model["assAmIds"].([]any)
	for _, ref := range controlVariable.FindAllStringSubmatch(skip, -1) {
		key := ref[1] + ref[2]
		prefix, _, qualified := strings.Cut(key, ".")
		if qualified && slices.Contains(declared, any(prefix)) && !slices.Contains(result, prefix) {
			result = append(result, prefix)
		}
	}
	return result
}

// Only the boolean decision goes into the task receipt. Mapped sibling inputs
// are temporary and never become parameters owned by the receiving job.
func resolveControlSkip(step document, own map[string]document, related []string, peers map[string][]*deploymentJob) (bool, error) {
	text := step.string("skip")
	matches := controlVariable.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return strings.EqualFold(text, "true"), nil
	}
	// A control decision only needs four characters. Still resolve every
	// variable so a later missing input is reported even after a mismatch.
	remaining, matchesTrue := "true", true
	consume := func(part string) {
		if len(part) > len(remaining) || !strings.EqualFold(part, remaining[:len(part)]) {
			matchesTrue = false
			return
		}
		remaining = remaining[len(part):]
	}
	for _, ref := range matches {
		literal, rest, _ := strings.Cut(text, ref[0])
		text = rest
		value, err := controlReferenceValue(ref, own, related, peers)
		if err != nil {
			return false, err
		}
		consume(literal)
		consume(value)
	}
	consume(text)
	skip := matchesTrue && remaining == ""
	step["skip"] = strconv.FormatBool(skip)
	return skip, nil
}

func controlReferenceValue(ref []string, own map[string]document, related []string, peers map[string][]*deploymentJob) (string, error) {
	token, scalar, hostKey, indexes, property := ref[0], ref[1], ref[2], ref[3], ref[4]
	key := scalar
	if hostKey != "" {
		key = hostKey
		// The original normal-field parser projects only word/dot host keys.
		// An index without a property is looked up literally.
		if property == "" || strings.Contains(hostKey, "-") {
			key, property = token[2:len(token)-1], ""
		}
	}
	param := own[key]
	var hosts []document
	prefix, local, qualified := strings.Cut(key, ".")
	if qualified && slices.Contains(related, prefix) {
		for _, source := range peers[prefix] {
			next, present := source.inputs[local]
			if !present {
				continue
			}
			if property != "" && next.string("type") == "hosts" && param != nil {
				var err error
				if hosts == nil {
					hosts, err = controlHosts(param)
					if err != nil {
						return "", err
					}
				}
				current, err := controlHosts(next)
				if err != nil {
					return "", err
				}
				hosts = append(current, hosts...)
			} else {
				hosts = nil
			}
			param = next
		}
	}
	if property == "" {
		if param["value"] == nil {
			return "", modelError("无法解析跳过参数")
		}
		return controlText(param["value"])
	}
	if param.string("type") != "hosts" {
		return "", nil
	}
	if hosts == nil {
		var err error
		hosts, err = controlHosts(param)
		if err != nil {
			return "", err
		}
	}
	return controlHostProperty(hosts, indexes, property)
}

func controlText(value any) (string, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	raw, err := json.Marshal(value)
	return string(raw), err
}

func controlHosts(input document) ([]document, error) {
	var data []byte
	var err error
	if raw, ok := input["value"].(string); ok {
		data = []byte(raw)
	} else {
		data, err = json.Marshal(input["value"])
	}
	var hosts []document
	if err != nil || json.Unmarshal(data, &hosts) != nil || hosts == nil {
		return nil, modelError("等待步骤的来源主机列表无效")
	}
	return hosts, nil
}

func controlHostProperty(hosts []document, indexes, property string) (string, error) {
	separator := " "
	for _, delim := range []string{",", ";"} {
		if strings.Contains(indexes, delim) {
			separator = delim
			break
		}
	}
	if indexes != "" && indexes != separator {
		var selected []document
		for _, raw := range strings.Split(strings.TrimRight(indexes, separator), separator) {
			index, err := strconv.Atoi(raw)
			if err != nil || index < 0 || index >= len(hosts) {
				return "", modelError("等待步骤的主机索引无效")
			}
			selected = append(selected, hosts[index])
		}
		hosts = selected
	}
	values := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if property == "auth" && host[property] != nil {
			// The original decrypts this field with the installation key.
			return "", modelError("等待步骤的主机认证属性需要原环境的解密配置")
		}
		val, err := controlText(host[property])
		if err != nil {
			return "", err
		}
		values = append(values, val)
	}
	return strings.Join(values, separator), nil
}

func savedControlModel(ctx context.Context, tx *sql.Tx, app string, job document) (document, error) {
	model, err := findDocument(ctx, tx, modelFamily, job.string("amId"), "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		// Imported control jobs can contain their own inputs without a model.
		return document{"amId": job["amId"]}, nil
	}
	return model, err
}

func storeControlBody(task, body document) error {
	if _, encoded := task["execBody"].(string); encoded {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		task["execBody"] = string(raw)
	} else {
		task["execBody"] = body
	}
	return nil
}

// All parameter projections for a step share the same owned group inputs.
type deploymentFieldValues struct {
	own     map[string]document
	related []string
	peers   map[string][]*deploymentJob
}

func (s service) loadDeploymentFields(ctx context.Context, tx *sql.Tx, app string, job, run document, inputs map[string]document, expressions []string) (deploymentFieldValues, error) {
	values := deploymentFieldValues{own: inputs}
	if run == nil || len(expressions) == 0 {
		return values, nil
	}
	model, err := savedControlModel(ctx, tx, app, job)
	if err != nil {
		return values, err
	}
	for _, text := range expressions {
		for _, ref := range referencedControlModels(text, model) {
			if !slices.Contains(values.related, ref) {
				values.related = append(values.related, ref)
			}
		}
	}
	sources, err := s.ownedControlJobs(ctx, tx, app, run, values.related)
	if err != nil {
		return values, err
	}
	values.peers = make(map[string][]*deploymentJob, len(values.related))
	for _, source := range sources {
		id := source.job.string("amId")
		values.peers[id] = append(values.peers[id], source)
	}
	return values, nil
}

func (v deploymentFieldValues) text(text string, limit int) (string, error) {
	var value strings.Builder
	offset := 0
	for _, pos := range controlVariable.FindAllStringIndex(text, -1) {
		token := text[pos[0]:pos[1]]
		resolved, err := controlReferenceValue(controlVariable.FindStringSubmatch(token), v.own, v.related, v.peers)
		if err != nil {
			return "", modelError("部署步骤引用的参数不可用")
		}
		if value.Len()+pos[0]-offset+len(resolved) > limit {
			return "", modelError("部署步骤参数过长")
		}
		value.WriteString(text[offset:pos[0]])
		value.WriteString(resolved)
		offset = pos[1]
	}
	value.WriteString(text[offset:])
	if value.Len() > limit {
		return "", modelError("部署步骤参数过长")
	}
	return value.String(), nil
}

func (s service) resolveDeploymentFields(ctx context.Context, tx *sql.Tx, app string, job, run document, inputs map[string]document, fields []*string, limit int) error {
	expressions := make([]string, len(fields))
	for i, field := range fields {
		expressions[i] = *field
	}
	values, err := s.loadDeploymentFields(ctx, tx, app, job, run, inputs, expressions)
	if err != nil {
		return err
	}
	for _, field := range fields {
		*field, err = values.text(*field, limit)
		if err != nil {
			return err
		}
	}
	return nil
}
