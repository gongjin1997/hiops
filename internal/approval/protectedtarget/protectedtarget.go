// Package protectedtarget decides whether a deployment requires an approved
// change plan based on the actual hosts it reaches, never solely on the target
// name declared in the request (方案 6.7 / ISS-11).
package protectedtarget

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	ErrUnknownTarget  = errors.New("部署目标不存在")
	ErrTargetMismatch = errors.New("请求的部署目标与实际部署的主机不符")
	ErrChangeRequired = errors.New("部署到受保护的部署目标需要关联已批准的变更")
	ErrNoHosts        = errors.New("没有解析出要部署的主机")
)

// Target is one registered deployment target under an environment.
type Target struct {
	Name      string
	Protected bool
}

// Environment describes the target registry and change-approval policy of an environment.
type Environment struct {
	Targets map[string]Target
	// DefaultTarget applies to hosts without an explicit target of their own
	// (such as Salt hosts or unlabelled hosts).
	DefaultTarget string
	// DefaultProtected marks DefaultTarget as protected even if Targets[DefaultTarget]
	// was not individually flagged.
	DefaultProtected bool
	// ChangeApprovalRequired forces every deployment in the environment to link
	// an approved change plan regardless of target protection.
	ChangeApprovalRequired bool
}

// Host represents one concrete host reached by a deployment plan.
type Host struct {
	ID     string
	Target string // empty when host has no explicit target and inherits DefaultTarget
}

// Request describes a deployment about to be admitted or queued.
type Request struct {
	DeclaredTarget  string // optional caller-declared target; verified against actual hosts
	Hosts           []Host
	ChangeID        string
	AllowEmptyHosts bool // true only for control-plane templates without host-targeting steps
}

// Decision records the resolved targets and protected hits for job metadata and audit.
type Decision struct {
	Targets          []string // distinct targets touched, sorted
	ProtectedTargets []string // distinct protected targets touched, sorted
	NeedsChange      bool
	ProtectedHits    []string // host IDs belonging to protected targets
}

// Decide evaluates a deployment against env. When a change is required, approved
// is invoked with the ChangeID and the required targets (ProtectedTargets when
// non-empty, otherwise Targets) to verify that the change plan is approved and
// matches the actual deployment target.
func Decide(env Environment, req Request, approved func(changeID string, requiredTargets []string) bool) (Decision, error) {
	var d Decision
	declared := strings.TrimSpace(req.DeclaredTarget)
	if declared != "" {
		if _, ok := env.Targets[declared]; !ok {
			return d, fmt.Errorf("%w：%s", ErrUnknownTarget, declared)
		}
	}

	if len(req.Hosts) == 0 {
		if !req.AllowEmptyHosts {
			return d, ErrNoHosts
		}
		effective := declared
		if effective == "" {
			effective = strings.TrimSpace(env.DefaultTarget)
		}
		if effective != "" {
			target, ok := env.Targets[effective]
			if !ok {
				return d, fmt.Errorf("%w：%s", ErrUnknownTarget, effective)
			}
			d.Targets = []string{effective}
			if target.Protected || (effective == strings.TrimSpace(env.DefaultTarget) && env.DefaultProtected) {
				d.ProtectedTargets = []string{effective}
			}
		} else if env.DefaultProtected {
			d.NeedsChange = true
		}
		d.NeedsChange = d.NeedsChange || env.ChangeApprovalRequired || len(d.ProtectedTargets) > 0
		if d.NeedsChange {
			requiredTargets := d.ProtectedTargets
			if len(requiredTargets) == 0 {
				requiredTargets = d.Targets
			}
			changeID := strings.TrimSpace(req.ChangeID)
			if changeID == "" || approved == nil || !approved(changeID, requiredTargets) {
				return d, ErrChangeRequired
			}
		}
		return d, nil
	}

	defaultTarget := strings.TrimSpace(env.DefaultTarget)
	for _, h := range req.Hosts {
		name := strings.TrimSpace(h.Target)
		if name == "" {
			name = defaultTarget
		}
		target, ok := env.Targets[name]
		if !ok {
			return d, fmt.Errorf("%w：主机 %s 的部署目标 %q", ErrUnknownTarget, h.ID, name)
		}
		if declared != "" && name != declared {
			return d, fmt.Errorf("%w：请求写的是 %s，主机 %s 属于 %s", ErrTargetMismatch, declared, h.ID, name)
		}
		if !slices.Contains(d.Targets, name) {
			d.Targets = append(d.Targets, name)
		}
		if target.Protected || (name == defaultTarget && env.DefaultProtected) {
			d.ProtectedHits = append(d.ProtectedHits, h.ID)
			if !slices.Contains(d.ProtectedTargets, name) {
				d.ProtectedTargets = append(d.ProtectedTargets, name)
			}
		}
	}
	slices.Sort(d.Targets)
	slices.Sort(d.ProtectedTargets)

	d.NeedsChange = env.ChangeApprovalRequired || len(d.ProtectedHits) > 0
	if d.NeedsChange {
		requiredTargets := d.ProtectedTargets
		if len(requiredTargets) == 0 {
			requiredTargets = d.Targets
		}
		changeID := strings.TrimSpace(req.ChangeID)
		if changeID == "" || approved == nil || !approved(changeID, requiredTargets) {
			if len(d.ProtectedHits) > 0 {
				return d, fmt.Errorf("%w（涉及主机：%s）", ErrChangeRequired, strings.Join(d.ProtectedHits, "、"))
			}
			return d, ErrChangeRequired
		}
	}
	return d, nil
}
