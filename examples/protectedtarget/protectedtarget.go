// Package protectedtarget decides whether a deployment needs an approved
// change by the hosts it actually reaches, not by the target name in the
// request (audit 2026-12-09, problem 10).
//
// Every entry point that deploys (stack deployment, run groups, engineering
// runs by template, flow runs, scheduled triggers) resolves the hosts with
// the same code the executor uses and calls Decide before anything is
// queued. The target name a caller sends is checked against those hosts and
// is never the basis of the decision.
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

// Target is a deployment target of an environment.
type Target struct {
	Name      string
	Protected bool
}

// Environment holds what the decision needs from the environment.
type Environment struct {
	Targets map[string]Target
	// DefaultTarget applies to hosts without a target of their own, such as
	// Salt hosts or hosts nobody has labelled.
	DefaultTarget string
	// ChangeApprovalRequired makes every deployment in the environment
	// need a change.
	ChangeApprovalRequired bool
}

// Host is one host the deployment will run on, as resolved from the
// template and its parameters.
type Host struct {
	ID     string
	Target string // "" when the host has no target of its own
}

// Request is one deployment about to be queued.
type Request struct {
	DeclaredTarget string // from the request body, query or header; may be empty
	Hosts          []Host
	ChangeID       string // the linked change, if any
}

// Decision explains the outcome, for the job record and the audit.
type Decision struct {
	Targets       []string // the targets the hosts belong to, sorted
	NeedsChange   bool
	ProtectedHits []string // hosts on protected targets
}

// Decide returns the decision, or an error that must stop the deployment.
// approved reports whether a change is approved for this deployment.
func Decide(env Environment, req Request, approved func(changeID string) bool) (Decision, error) {
	var d Decision
	if req.DeclaredTarget != "" {
		if _, ok := env.Targets[req.DeclaredTarget]; !ok {
			return d, fmt.Errorf("%w：%s", ErrUnknownTarget, req.DeclaredTarget)
		}
	}
	if len(req.Hosts) == 0 {
		return d, ErrNoHosts
	}
	for _, h := range req.Hosts {
		name := h.Target
		if name == "" {
			name = env.DefaultTarget
		}
		target, ok := env.Targets[name]
		if !ok {
			return d, fmt.Errorf("%w：主机 %s 的部署目标 %q", ErrUnknownTarget, h.ID, name)
		}
		if req.DeclaredTarget != "" && name != req.DeclaredTarget {
			return d, fmt.Errorf("%w：请求写的是 %s，主机 %s 属于 %s", ErrTargetMismatch, req.DeclaredTarget, h.ID, name)
		}
		if !slices.Contains(d.Targets, name) {
			d.Targets = append(d.Targets, name)
		}
		if target.Protected {
			d.ProtectedHits = append(d.ProtectedHits, h.ID)
		}
	}
	slices.Sort(d.Targets)
	d.NeedsChange = env.ChangeApprovalRequired || len(d.ProtectedHits) > 0
	if d.NeedsChange && (req.ChangeID == "" || !approved(req.ChangeID)) {
		return d, fmt.Errorf("%w（涉及主机：%s）", ErrChangeRequired, strings.Join(d.ProtectedHits, "、"))
	}
	return d, nil
}
