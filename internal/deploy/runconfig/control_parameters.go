package runconfig

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
)

// ControlVariable matches normal fields (embedded scalar references) and whole-field host projections.
var ControlVariable = regexp.MustCompile(`\$\{([\w.-]+)\}|\A\$\{([\w.-]+)\[((?:\d[\s,;])*\d?|[\s,;]?)\](?:\[(\w+)\])?\}\z`)

func ReferencedControlModels(skip string, model contract.Document) []string {
	var result []string
	declared, _ := model["assAmIds"].([]any)
	for _, ref := range ControlVariable.FindAllStringSubmatch(skip, -1) {
		key := ref[1] + ref[2]
		prefix, _, qualified := strings.Cut(key, ".")
		if qualified && slices.Contains(declared, any(prefix)) && !slices.Contains(result, prefix) {
			result = append(result, prefix)
		}
	}
	return result
}

// ResolveControlSkip resolves only the boolean decision for the task receipt.
// Mapped sibling inputs are temporary and never become parameters owned by the receiving job.
func ResolveControlSkip(step contract.Document, own map[string]contract.Document, related []string, peers map[string][]*contract.DeploymentJob) (bool, error) {
	text := step.String("skip")
	matches := ControlVariable.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return strings.EqualFold(text, "true"), nil
	}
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
		value, err := ControlReferenceValue(ref, own, related, peers)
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

func ControlReferenceValue(ref []string, own map[string]contract.Document, related []string, peers map[string][]*contract.DeploymentJob) (string, error) {
	token, scalar, hostKey, indexes, property := ref[0], ref[1], ref[2], ref[3], ref[4]
	key := scalar
	if hostKey != "" {
		key = hostKey
		if property == "" || strings.Contains(hostKey, "-") {
			key, property = token[2:len(token)-1], ""
		}
	}
	param := own[key]
	var hosts []contract.Document
	prefix, local, qualified := strings.Cut(key, ".")
	if qualified && slices.Contains(related, prefix) {
		for _, source := range peers[prefix] {
			next, present := source.Inputs[local]
			if !present {
				continue
			}
			if property != "" && next.String("type") == "hosts" && param != nil {
				var err error
				if hosts == nil {
					hosts, err = ControlHosts(param)
					if err != nil {
						return "", err
					}
				}
				current, err := ControlHosts(next)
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
			return "", contract.ModelError("无法解析跳过参数")
		}
		return ControlText(param["value"])
	}
	if param.String("type") != "hosts" {
		return "", nil
	}
	if hosts == nil {
		var err error
		hosts, err = ControlHosts(param)
		if err != nil {
			return "", err
		}
	}
	return ControlHostProperty(hosts, indexes, property)
}

func ControlText(value any) (string, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	raw, err := json.Marshal(value)
	return string(raw), err
}

func ControlHosts(input contract.Document) ([]contract.Document, error) {
	var data []byte
	var err error
	if raw, ok := input["value"].(string); ok {
		data = []byte(raw)
	} else {
		data, err = json.Marshal(input["value"])
	}
	var hosts []contract.Document
	if err != nil || json.Unmarshal(data, &hosts) != nil || hosts == nil {
		return nil, contract.ModelError("等待步骤的来源主机列表无效")
	}
	return hosts, nil
}

func ControlHostProperty(hosts []contract.Document, indexes, property string) (string, error) {
	separator := " "
	for _, delim := range []string{",", ";"} {
		if strings.Contains(indexes, delim) {
			separator = delim
			break
		}
	}
	if indexes != "" && indexes != separator {
		var selected []contract.Document
		for _, raw := range strings.Split(strings.TrimRight(indexes, separator), separator) {
			index, err := strconv.Atoi(raw)
			if err != nil || index < 0 || index >= len(hosts) {
				return "", contract.ModelError("等待步骤的主机索引无效")
			}
			selected = append(selected, hosts[index])
		}
		hosts = selected
	}
	values := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if property == "auth" && host[property] != nil {
			return "", contract.ModelError("等待步骤的主机认证属性需要原环境的解密配置")
		}
		val, err := ControlText(host[property])
		if err != nil {
			return "", err
		}
		values = append(values, val)
	}
	return strings.Join(values, separator), nil
}

func SavedControlModel(ctx context.Context, tx *sql.Tx, app string, job contract.Document) (contract.Document, error) {
	model, err := contract.FindDocument(ctx, tx, contract.ModelFamily, job.String("amId"), "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Document{"amId": job["amId"]}, nil
	}
	return model, err
}

func StoreControlBody(task, body contract.Document) error {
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

// DeploymentFieldValues holds shared owned group inputs for parameter projections.
type DeploymentFieldValues struct {
	Own     map[string]contract.Document
	Related []string
	Peers   map[string][]*contract.DeploymentJob
}

func (s Service) LoadDeploymentFields(ctx context.Context, tx *sql.Tx, app string, job, run contract.Document, inputs map[string]contract.Document, expressions []string) (DeploymentFieldValues, error) {
	values := DeploymentFieldValues{Own: inputs}
	if run == nil || len(expressions) == 0 {
		return values, nil
	}
	model, err := SavedControlModel(ctx, tx, app, job)
	if err != nil {
		return values, err
	}
	for _, text := range expressions {
		for _, ref := range ReferencedControlModels(text, model) {
			if !slices.Contains(values.Related, ref) {
				values.Related = append(values.Related, ref)
			}
		}
	}
	sources, err := s.OwnedControlJobs(ctx, tx, app, run, values.Related)
	if err != nil {
		return values, err
	}
	values.Peers = make(map[string][]*contract.DeploymentJob, len(values.Related))
	for _, source := range sources {
		id := source.Job.String("amId")
		values.Peers[id] = append(values.Peers[id], source)
	}
	return values, nil
}

func (v DeploymentFieldValues) Text(text string, limit int) (string, error) {
	var value strings.Builder
	offset := 0
	for _, pos := range ControlVariable.FindAllStringIndex(text, -1) {
		token := text[pos[0]:pos[1]]
		resolved, err := ControlReferenceValue(ControlVariable.FindStringSubmatch(token), v.Own, v.Related, v.Peers)
		if err != nil {
			return "", contract.ModelError("部署步骤引用的参数不可用")
		}
		if value.Len()+pos[0]-offset+len(resolved) > limit {
			return "", contract.ModelError("部署步骤参数过长")
		}
		value.WriteString(text[offset:pos[0]])
		value.WriteString(resolved)
		offset = pos[1]
	}
	value.WriteString(text[offset:])
	if value.Len() > limit {
		return "", contract.ModelError("部署步骤参数过长")
	}
	return value.String(), nil
}

func (s Service) ResolveDeploymentFields(ctx context.Context, tx *sql.Tx, app string, job, run contract.Document, inputs map[string]contract.Document, fields []*string, limit int) error {
	expressions := make([]string, len(fields))
	for i, field := range fields {
		expressions[i] = *field
	}
	values, err := s.LoadDeploymentFields(ctx, tx, app, job, run, inputs, expressions)
	if err != nil {
		return err
	}
	for _, field := range fields {
		*field, err = values.Text(*field, limit)
		if err != nil {
			return err
		}
	}
	return nil
}

var (
	ELBHostToken     = regexp.MustCompile(`\$\{([\w]+(?:\.[\w]+)?)(?:\[([0-9](?:,[0-9])*)\])?\}`)
	ErrCloudELBInput = contract.ModelError("主机列表参数格式无效")
)

func CloudELBObjects(raw any) ([]contract.Document, bool) {
	switch rows := raw.(type) {
	case []contract.Document:
		return rows, true
	case []any:
		values := make([]contract.Document, 0, len(rows))
		for _, item := range rows {
			row, ok := CloudELBObject(item)
			if !ok {
				return nil, false
			}
			values = append(values, row)
		}
		return values, true
	}
	return nil, false
}

func CloudELBObject(value any) (contract.Document, bool) {
	switch row := value.(type) {
	case contract.Document:
		return row, row != nil
	case map[string]any:
		return contract.Document(row), row != nil
	}
	return nil, false
}

func CloudELBInteger(raw any, max int) (int, bool) {
	var text string
	switch value := raw.(type) {
	case string:
		text = value
	case json.Number:
		text = value.String()
	case int:
		text = strconv.Itoa(value)
	case float64:
		text = strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return 0, false
	}
	if text == "" || strings.IndexFunc(text, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	value, err := strconv.Atoi(text)
	return value, err == nil && value >= 1 && value <= max
}

func (v DeploymentFieldValues) ResourceHosts(tokens [][]string) ([]contract.Document, error) {
	seen := map[string]int{}
	hosts := []contract.Document{}
	for _, t := range tokens {
		group, err := v.ResourceHostGroup(t)
		if err != nil {
			return nil, err
		}
		for _, row := range group {
			name := row.String("hostName")
			if name == "" {
				continue
			}
			host := contract.Document{"hostName": name, "ip": row.String("ip")}
			if i, ok := seen[name]; ok {
				hosts[i] = host
				continue
			}
			if len(hosts) >= 1000 {
				return nil, ErrCloudELBInput
			}
			seen[name] = len(hosts)
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}

func (v DeploymentFieldValues) ResourceHostGroup(t []string) ([]contract.Document, error) {
	var group []contract.Document
	var err error
	prefix, key, qualified := strings.Cut(t[1], ".")
	if qualified && slices.Contains(v.Related, prefix) {
		for _, peer := range v.Peers[prefix] {
			if peer.Inputs[key] == nil {
				continue
			}
			rows, err := ControlHosts(peer.Inputs[key])
			if err != nil {
				return nil, err
			}
			group = append(rows, group...)
		}
	}
	if group == nil {
		group, err = ControlHosts(v.Own[t[1]])
		if err != nil {
			return nil, ErrCloudELBInput
		}
	}
	if t[2] != "" {
		var selected []contract.Document
		for _, idx := range strings.Split(t[2], ",") {
			n, _ := strconv.Atoi(idx)
			if n >= len(group) {
				return nil, ErrCloudELBInput
			}
			selected = append(selected, group[n])
		}
		group = selected
	}
	return group, nil
}

func ModelParameterMatches(_, decl, value contract.Document) bool {
	if value["value"] == nil {
		return false
	}
	declType, declOK := contract.NormalizeLegacyParamType(decl.String("type"))
	valType, valOK := contract.NormalizeLegacyParamType(value.String("type"))
	if !declOK || !valOK {
		return decl.String("type") == value.String("type")
	}
	if declType != valType {
		return false
	}
	if declType == contract.ParamTypeBoolean {
		_, provided, ok := contract.ParseStrictBoolValue(value["value"])
		return provided && ok
	}
	return true
}

func ReadResourceExecution(task contract.Document) (contract.Document, error) {
	switch value := task["execBody"].(type) {
	case map[string]any:
		return contract.Document(value), nil
	case string:
		if value == "" || value == "-" {
			return nil, nil
		}
		body, err := contract.DecodeDocument([]byte(value))
		if err != nil {
			return nil, contract.ModelError("任务执行记录无效")
		}
		return body, nil
	case nil:
		return nil, nil
	default:
		return nil, contract.ModelError("任务执行记录无效")
	}
}

func (s Service) CanDeployStack(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	if actor == "" || action == "" || s.AuthorizeStackDeploy == nil {
		return false, nil
	}
	return s.AuthorizeStackDeploy(ctx, tx, actor, action, stable)
}

func ParseRuntimeAttachment(raw string) (int64, string, string, string, bool) {
	sizeText, rest, split := strings.Cut(raw, ":")
	hash, location, withHash := strings.Cut(rest, ":")
	provider, key, withKey := strings.Cut(location, ":")
	size, countErr := strconv.ParseInt(sizeText, 10, 64)
	_, digestErr := hex.DecodeString(hash)
	valid := split && withHash && withKey && countErr == nil && size > 0 && size <= contract.MaxArchive &&
		len(hash) == 32 && digestErr == nil && provider == "S3File"
	return size, hash, provider, key, valid
}
