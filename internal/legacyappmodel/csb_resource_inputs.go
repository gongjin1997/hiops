package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var dnsNormalFields = []string{"sourceName", "zoneId", "recordName", "recordDescription", "recordType", "records"}
var elbNormalFields = []string{"sourceName", "elbName", "description", "vpcId", "vipSubnetId", "subnetId", "protocol", "lbAlgorithm", "delay", "maxRetries", "timeout", "type", "urlPath"}

// The release accepts consecutive host groups with optional zero-based indexes.
// Keep host objects private; only their name and address belong in an ELB request.
var elbHostToken = regexp.MustCompile(`\$\{([\w]+(?:\.[\w]+)?)(?:\[([0-9](?:,[0-9])*)\])?\}`)

func resourceNormalFields(kind string) []string {
	if kind == cloudDNSStep {
		return dnsNormalFields
	}
	return elbNormalFields
}

func resourceStepSpec(step document) document {
	kind := step.string("stepType")
	point := document{"stepType": kind}
	for _, key := range resourceNormalFields(kind) {
		if step[key] != nil {
			point[key] = step[key]
		}
	}
	for _, key := range []string{"region", "vpcid", "protocolPort", "relatedEc2", "outParam"} {
		if step[key] != nil && (kind == cloudELBStep || key == "region") {
			point[key] = step[key]
		}
	}
	return point
}

func (p *CSBStackProvider) bindResourceContext(actor string, source document) (document, error) {
	point := maps.Clone(source)
	for key, raw := range point {
		text, ok := raw.(string)
		if !ok {
			continue
		}
		value, err := p.taskField(actor, text)
		if err != nil {
			return nil, err
		}
		point[key] = value
	}
	return point, nil
}

func (p *Provider) validateResourceAdmission(app, binding, actor string, source document) error {
	if binding == "" || p.resourceBinding(app) != binding {
		return errCSBStackTarget
	}
	point, err := p.csbStack.bindResourceContext(actor, source)
	if err != nil {
		return err
	}
	kind, name := point.string("stepType"), point.string("sourceName")
	if !controlVariable.MatchString(name) && (kind != cloudELBStep || !hasDeploymentFunction(name)) {
		if _, ok := p.csbStack.resources[resourceTargetKey{kind, name}]; !ok {
			return errCSBStackTarget
		}
	} else {
		found := false
		for key := range p.csbStack.resources {
			if key.kind == kind {
				found = true
				break
			}
		}
		if !found {
			return errCSBStackTarget
		}
	}
	raw, err := json.Marshal(point)
	if err != nil || len(raw) > maxCSBStackBody || kind != cloudELBStep && csbStackFunction.Match(raw) {
		return errCSBStackTarget
	}
	// A typed field may consume output of an earlier step. The worker repeats
	// full validation of the resolved request before reserving a remote write.
	if strings.Contains(string(raw), "${") || kind == cloudELBStep && hasDeploymentFunction(string(raw)) {
		return nil
	}
	if err := resourceArrays(point); err != nil {
		return err
	}
	if point.string("stepType") == cloudELBStep {
		hosts, _ := cloudELBObjects(point["relatedEc2"])
		if len(nameOnlyBackends(hosts)) > 0 {
			return nil
		}
	}
	_, _, err = p.renderCSBResource(app, binding, point)
	return err
}

func resourceArray(input any) ([]document, error) {
	if text, ok := input.(string); ok {
		var rows []document
		if json.Unmarshal([]byte(text), &rows) != nil || rows == nil {
			return nil, errCloudELBInput
		}
		return rows, nil
	}
	rows, ok := cloudELBObjects(input)
	if !ok {
		return nil, errCloudELBInput
	}
	return rows, nil
}

func resourceArrays(point document) error {
	if point.string("stepType") != cloudELBStep {
		return nil
	}
	for _, field := range []string{"protocolPort", "relatedEc2"} {
		rows, err := resourceArray(point[field])
		if err != nil {
			return err
		}
		point[field] = rows
	}
	return nil
}

type resourceField struct {
	object document
	key    string
}

func (s service) resolveResourceFields(ctx context.Context, tx *sql.Tx, app string, job, run document, inputs map[string]document, source document) (document, error) {
	point := maps.Clone(source)
	var fields []resourceField
	var expressions []string
	add := func(object document, key string) {
		if value, ok := object[key].(string); ok && controlVariable.MatchString(value) {
			fields = append(fields, resourceField{object, key})
			expressions = append(expressions, value)
		}
	}
	for _, key := range resourceNormalFields(point.string("stepType")) {
		add(point, key)
	}
	var hostRefs [][]string
	if point.string("stepType") == cloudELBStep {
		if text, isText := point["protocolPort"].(string); isText && !strings.HasPrefix(strings.TrimSpace(text), "[") {
			add(point, "protocolPort")
		} else {
			rows, err := resourceArray(point["protocolPort"])
			if err != nil {
				return nil, err
			}
			cloned := make([]document, len(rows))
			for i, row := range rows {
				cloned[i] = maps.Clone(row)
				for _, key := range []string{"listenerPort", "poolPort", "monitorPort"} {
					add(cloned[i], key)
				}
			}
			point["protocolPort"] = cloned
		}
		if expr, ok := point["relatedEc2"].(string); ok && strings.HasPrefix(expr, "${") {
			hostRefs = elbHostToken.FindAllStringSubmatch(expr, -1)
			if len(hostRefs) == 0 || len(hostRefs) > 256 {
				return nil, errCloudELBInput
			}
			end := 0
			for _, ref := range hostRefs {
				if !strings.HasPrefix(expr[end:], ref[0]) {
					return nil, errCloudELBInput
				}
				end += len(ref[0])
				expressions = append(expressions, "${"+ref[1]+"}")
			}
			if end != len(expr) {
				return nil, errCloudELBInput
			}
		}
	}
	values, err := s.loadDeploymentFields(ctx, tx, app, job, run, inputs, expressions)
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		text, err := values.text(field.object.string(field.key), maxCSBStackBody)
		if err != nil {
			return nil, err
		}
		field.object[field.key] = text
	}
	if len(hostRefs) > 0 {
		point["relatedEc2"], err = values.resourceHosts(hostRefs)
		if err != nil {
			return nil, err
		}
	}
	if err := resourceArrays(point); err != nil {
		return nil, err
	}
	if point.string("stepType") == cloudELBStep {
		// resourceArrays can reuse nested maps from an already typed array
		// fed by an admitted body. Keep function substitution isolated.
		rows, _ := cloudELBObjects(point["protocolPort"])
		cloned := make([]document, len(rows))
		for i, row := range rows {
			cloned[i] = maps.Clone(row)
		}
		point["protocolPort"] = cloned
	}
	return point, nil
}

func (v deploymentFieldValues) resourceHosts(tokens [][]string) ([]document, error) {
	seen := map[string]int{}
	hosts := []document{}
	for _, t := range tokens {
		group, err := v.resourceHostGroup(t)
		if err != nil {
			return nil, err
		}
		for _, row := range group {
			name := row.string("hostName")
			if name == "" {
				continue
			}
			host := document{"hostName": name, "ip": row.string("ip")}
			if i, ok := seen[name]; ok {
				hosts[i] = host
				continue
			}
			if len(hosts) >= 1000 {
				return nil, errCloudELBInput
			}
			seen[name] = len(hosts)
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}

func (v deploymentFieldValues) resourceHostGroup(t []string) ([]document, error) {
	var group []document
	var err error
	prefix, key, qualified := strings.Cut(t[1], ".")
	if qualified && slices.Contains(v.related, prefix) {
		for _, peer := range v.peers[prefix] {
			if peer.inputs[key] == nil {
				continue
			}
			rows, err := controlHosts(peer.inputs[key])
			if err != nil {
				return nil, err
			}
			group = append(rows, group...)
		}
	}
	if group == nil {
		group, err = controlHosts(v.own[t[1]])
		if err != nil {
			return nil, errCloudELBInput
		}
	}
	if t[2] != "" {
		var selected []document
		for _, idx := range strings.Split(t[2], ",") {
			n, _ := strconv.Atoi(idx)
			if n >= len(group) {
				return nil, errCloudELBInput
			}
			selected = append(selected, group[n])
		}
		group = selected
	}
	return group, nil
}
