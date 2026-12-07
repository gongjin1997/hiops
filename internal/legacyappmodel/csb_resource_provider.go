package legacyappmodel

import (
	"encoding/json"
	"slices"
	"strings"
)

const cloudDNSStep = "createCloudDns"
const cloudELBStep = "createCloudELB"
const resourceStackPlugin = "local-iac-resource"

type CSBResourceTarget struct {
	StackName      string         `json:"stackName"`
	Region         string         `json:"region"`
	ImportExisting string         `json:"importExisting,omitempty"`
	DNS            *CloudDNSScope `json:"dns,omitempty"`
	ELB            *CloudELBScope `json:"elb,omitempty"`
}

type resourceTargetKey struct{ kind, name string }

func (p *CSBStackProvider) configureResources(targets []CSBResourceTarget) error {
	if len(targets) == 0 {
		return nil
	}
	p.resources = make(map[resourceTargetKey]CSBResourceTarget, len(targets))
	hashes := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.ImportExisting == "" {
			target.ImportExisting = "true"
		}
		if !validCSBStackReceiptID(target.StackName) || !csbStackToken.MatchString(target.Region) ||
			target.ImportExisting != "true" && target.ImportExisting != "false" || (target.DNS == nil) == (target.ELB == nil) {
			return errCSBStackRegistration
		}
		kind := cloudDNSStep
		if target.DNS != nil {
			scope, err := normalizeCloudDNSScope(*target.DNS)
			if err != nil {
				return err
			}
			target.DNS = &scope
		} else {
			kind = cloudELBStep
			scope, err := normalizeCloudELBScope(*target.ELB)
			if err != nil {
				return err
			}
			target.ELB = &scope
		}
		key := resourceTargetKey{kind, target.StackName}
		if _, exists := p.resources[key]; exists {
			return errCSBStackRegistration
		}
		p.resources[key] = target
		raw, err := json.Marshal(target)
		if err != nil {
			return err
		}
		hashes = append(hashes, csbStackHash(string(raw)))
	}
	slices.Sort(hashes)
	// The original raw-template binding remains valid when an installation
	// enables typed resources. A mixed graph pins both sets of approvals.
	approval := []string{"iac-resources-v1", p.scope}
	if p.config.Authorization != "" && p.config.AuthorizationTenant == "" {
		approval = append(approval, csbStackHash("resource-credential\x00"+p.config.Authorization))
	}
	p.resourceScope = csbStackHash(strings.Join(append(approval, hashes...), "\x00"))
	return nil
}

func stackPlugin(plugin string) bool {
	return plugin == csbStackPlugin || plugin == resourceStackPlugin || supportsELBCreate(plugin)
}

func resourceStep(kind string) bool {
	return kind == cloudDNSStep || kind == cloudELBStep
}

func (in CSBStackInput) stepType() string {
	if in.ECS != nil {
		return ecsStepType
	}
	if in.EKS != nil {
		return eksStepType
	}
	if in.Component != nil {
		return componentStepType
	}
	if in.ECR != nil {
		return ecrStepType
	}
	if in.XAC != nil {
		return xacStepType
	}
	if in.Resource != nil {
		return in.Resource.string("stepType")
	}
	return "deployByCsb"
}

func (in CSBStackInput) receiptField() string {
	if in.ECS != nil {
		return "deployId"
	}
	if in.EKS != nil {
		return "clusterId"
	}
	if in.Component != nil {
		return "jobId"
	}
	if in.ECR != nil {
		return "repoId"
	}
	if in.Resource != nil {
		return "deployId"
	}
	return "thirdJobId"
}

func (p *Provider) resourceBinding(app string) string {
	if p.CSBStackBinding(app) == "" {
		return ""
	}
	return p.csbStack.resourceScope
}

func (p *Provider) currentStackBinding(app, binding string) bool {
	return binding != "" && (p.CSBStackBinding(app) == binding || p.resourceBinding(app) == binding)
}

func (p *Provider) renderCSBResource(app, binding string, point document) (CSBStackTarget, string, error) {
	kind, name := point.string("stepType"), point.string("sourceName")
	if binding == "" || p.resourceBinding(app) != binding {
		return CSBStackTarget{}, "", errCSBStackTarget
	}
	target, ok := p.csbStack.resources[resourceTargetKey{kind, name}]
	if !ok || point.string("region") != "" && point.string("region") != target.Region {
		return CSBStackTarget{}, "", errCSBStackTarget
	}
	input, encodeErr := json.Marshal(point)
	if encodeErr != nil || len(input) > maxCSBStackBody ||
		kind == cloudELBStep && hasDeploymentFunction(string(input)) ||
		kind != cloudELBStep && csbStackFunction.Match(input) {
		return CSBStackTarget{}, "", errCSBStackTarget
	}
	var body document
	var count int
	var err error
	switch kind {
	case cloudDNSStep:
		body, err = buildCloudDNSApplication(point, target)
		count = 1
	case cloudELBStep:
		body, count, err = buildCloudELBApplication(point, name, target.Region, target.ImportExisting, *target.ELB)
	default:
		return CSBStackTarget{}, "", errCSBStackTarget
	}
	if err != nil {
		return CSBStackTarget{}, "", err
	}
	raw, err := json.Marshal(body)
	if err != nil || len(raw) > maxCSBStackBody || count < 1 {
		return CSBStackTarget{}, "", errCSBStackTarget
	}
	return CSBStackTarget{StackName: name, BodyFormat: "json", componentCount: count}, string(raw), nil
}

// CheckIacResult reconciles one Application, including components already
// imported at the site. The generic raw-stack handler uses a different result contract.
func csbResourceReceipt(point, reply, metadata document, expected int, id string) CSBStackReceipt {
	unknown := CSBStackReceipt{Outcome: CSBStackUnknown}
	state := strings.ToUpper(metadata.string("status"))
	if !iacReplyOK(reply, true) || !iacReplyOK(metadata, false) {
		return unknown
	}
	switch state {
	case "RUNNING", "PENDING", "BUILDING", "UPDATING", "INIT":
		return CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: state}
	case "FAILED", "FAIL":
		if state == "FAILED" && objectField(reply, "fail") == nil {
			return unknown
		}
		return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Status: state, Terminal: true}
	case "SUCCESS":
		counts := objectField(reply, "num")
		total, created, imported := iacResourceCount(counts["totalNum"]), iacResourceCount(counts["successNum"]), iacResourceCount(counts["importNum"])
		// The original ELB checker accepts a complete provider summary even
		// when imported and created resources are counted differently from
		// the submitted component array. DNS creates exactly one record.
		if total < 1 || (point.string("stepType") == cloudDNSStep && total != int64(expected)) || created < 0 || imported < 0 || created+imported != total {
			return unknown
		}
		res := CSBStackReceipt{Outcome: CSBStackSucceeded, ID: id, Status: state, Terminal: true,
			ResourceCounts: map[string]int{"success": int(created), "imported": int(imported)}}
		if point.string("stepType") == cloudELBStep {
			outputs, ok := cloudELBOutputs(point, reply)
			if !ok {
				return unknown
			}
			res.Outputs = outputs
		} else if objectField(reply, "success") == nil {
			return unknown
		}
		return res
	default:
		return unknown
	}
}
