package protectedtarget_test

import (
	"errors"
	"slices"
	"testing"

	"hiops/internal/approval/protectedtarget"
)

func sampleEnv(defaultTarget string, defaultProtected, changeRequired bool) protectedtarget.Environment {
	return protectedtarget.Environment{
		Targets: map[string]protectedtarget.Target{
			"staging":    {Name: "staging", Protected: false},
			"production": {Name: "production", Protected: true},
		},
		DefaultTarget:          defaultTarget,
		DefaultProtected:       defaultProtected,
		ChangeApprovalRequired: changeRequired,
	}
}

func TestDecideRejectsMismatchedOrUnknownDeclaredTarget(t *testing.T) {
	env := sampleEnv("staging", false, false)

	// Host is in production, request lies and claims staging.
	_, err := protectedtarget.Decide(env, protectedtarget.Request{
		DeclaredTarget: "staging",
		Hosts:          []protectedtarget.Host{{ID: "prod-1", Target: "production"}},
	}, nil)
	if !errors.Is(err, protectedtarget.ErrTargetMismatch) {
		t.Fatalf("expected ErrTargetMismatch, got %v", err)
	}

	// Host is in production, request claims a nonexistent target.
	_, err = protectedtarget.Decide(env, protectedtarget.Request{
		DeclaredTarget: "ghost-env",
		Hosts:          []protectedtarget.Host{{ID: "prod-1", Target: "production"}},
	}, nil)
	if !errors.Is(err, protectedtarget.ErrUnknownTarget) {
		t.Fatalf("expected ErrUnknownTarget, got %v", err)
	}
}

func TestDecideRequiresChangeWhenOmittedTargetHitsProtectedHost(t *testing.T) {
	env := sampleEnv("staging", false, false)

	// Default target is unprotected staging, request omits target, but actual host is production.
	_, err := protectedtarget.Decide(env, protectedtarget.Request{
		Hosts: []protectedtarget.Host{
			{ID: "stg-1", Target: "staging"},
			{ID: "prod-1", Target: "production"},
		},
	}, nil)
	if !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("expected ErrChangeRequired, got %v", err)
	}

	// Change plan approved only for staging must NOT unlock production host.
	_, err = protectedtarget.Decide(env, protectedtarget.Request{
		Hosts:    []protectedtarget.Host{{ID: "prod-1", Target: "production"}},
		ChangeID: "chg-staging",
	}, func(changeID string, targets []string) bool {
		return changeID == "chg-staging" && slices.Equal(targets, []string{"staging"})
	})
	if !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("staging change plan must not authorize production host, got %v", err)
	}

	// Approved change plan matching production succeeds and reports resolved targets + protected hits.
	d, err := protectedtarget.Decide(env, protectedtarget.Request{
		Hosts: []protectedtarget.Host{
			{ID: "stg-1", Target: "staging"},
			{ID: "prod-1", Target: "production"},
		},
		ChangeID: "chg-prod",
	}, func(changeID string, targets []string) bool {
		return changeID == "chg-prod" && slices.Equal(targets, []string{"production"})
	})
	if err != nil {
		t.Fatalf("expected approved production change to succeed, got %v", err)
	}
	if !d.NeedsChange || !slices.Equal(d.ProtectedHits, []string{"prod-1"}) || !slices.Equal(d.Targets, []string{"production", "staging"}) {
		t.Fatalf("unexpected decision: %+v", d)
	}
}

func TestDecideUnlabelledHostInheritsDefaultTargetAndEnvPolicy(t *testing.T) {
	// Salt/unlabelled host inherits protected default -> blocked without change.
	prodDefault := sampleEnv("production", true, false)
	_, err := protectedtarget.Decide(prodDefault, protectedtarget.Request{
		Hosts: []protectedtarget.Host{{ID: "salt-minion-1", Target: ""}},
	}, nil)
	if !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("unlabelled host under protected default must require change, got %v", err)
	}

	// Salt/unlabelled host under unprotected default without env-wide change requirement -> allowed.
	stgDefault := sampleEnv("staging", false, false)
	d, err := protectedtarget.Decide(stgDefault, protectedtarget.Request{
		Hosts: []protectedtarget.Host{{ID: "salt-minion-1", Target: ""}},
	}, nil)
	if err != nil || d.NeedsChange || !slices.Equal(d.Targets, []string{"staging"}) {
		t.Fatalf("expected unlabelled host under staging default to succeed, got d=%+v err=%v", d, err)
	}

	// Env-wide ChangeApprovalRequired blocks even staging host without approved change.
	strictEnv := sampleEnv("staging", false, true)
	_, err = protectedtarget.Decide(strictEnv, protectedtarget.Request{
		DeclaredTarget: "staging",
		Hosts:          []protectedtarget.Host{{ID: "stg-1", Target: "staging"}},
	}, nil)
	if !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("change_approval_required must block staging host without change, got %v", err)
	}
}

func TestDecideEmptyHostsBehavior(t *testing.T) {
	env := sampleEnv("staging", false, false)

	// Host-targeting deployment with no resolved hosts fails with ErrNoHosts.
	if _, err := protectedtarget.Decide(env, protectedtarget.Request{}, nil); !errors.Is(err, protectedtarget.ErrNoHosts) {
		t.Fatalf("expected ErrNoHosts, got %v", err)
	}

	// Hostless control-plane template still rejects unknown declared target and enforces protected target.
	if _, err := protectedtarget.Decide(env, protectedtarget.Request{
		DeclaredTarget:  "nonexistent",
		AllowEmptyHosts: true,
	}, nil); !errors.Is(err, protectedtarget.ErrUnknownTarget) {
		t.Fatalf("expected ErrUnknownTarget for hostless template, got %v", err)
	}
	if _, err := protectedtarget.Decide(env, protectedtarget.Request{
		DeclaredTarget:  "production",
		AllowEmptyHosts: true,
	}, nil); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("expected ErrChangeRequired for hostless production template, got %v", err)
	}
	if d, err := protectedtarget.Decide(env, protectedtarget.Request{
		AllowEmptyHosts: true,
	}, nil); err != nil || d.NeedsChange {
		t.Fatalf("expected hostless template under unprotected default to pass, got d=%+v err=%v", d, err)
	}

	// Issue 10b: When environment DefaultTarget is protected, a hostless template declaring
	// an unprotected target ("staging") MUST STILL require an approved change for the stricter target!
	prodDefaultEnv := sampleEnv("production", true, false)
	if _, err := protectedtarget.Decide(prodDefaultEnv, protectedtarget.Request{
		DeclaredTarget:  "staging",
		AllowEmptyHosts: true,
	}, nil); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("hostless template declaring staging under protected default must require change, got %v", err)
	}
	d, err := protectedtarget.Decide(prodDefaultEnv, protectedtarget.Request{
		DeclaredTarget:  "staging",
		AllowEmptyHosts: true,
		ChangeID:        "chg-prod-hostless",
	}, func(cid string, reqTargets []string) bool {
		return cid == "chg-prod-hostless" && slices.Equal(reqTargets, []string{"production"})
	})
	if err != nil || !d.NeedsChange || !slices.Equal(d.ProtectedTargets, []string{"production"}) {
		t.Fatalf("hostless template with approved production change should succeed, got d=%+v err=%v", d, err)
	}

	// Issue 10a: Dynamic runtime-resolved host step (HasDynamicHosts=true) in an environment with
	// a protected target MUST require an approved change at submission time, even when earlier
	// static steps target staging or when no static hosts are resolved.
	if _, err := protectedtarget.Decide(env, protectedtarget.Request{
		DeclaredTarget:  "staging",
		Hosts:           []protectedtarget.Host{{ID: "stg-1", Target: "staging"}},
		HasDynamicHosts: true,
	}, nil); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("dynamic host step with static staging host in env with protected target must require change, got %v", err)
	}
	if _, err := protectedtarget.Decide(env, protectedtarget.Request{
		AllowEmptyHosts: true,
		HasDynamicHosts: true,
	}, nil); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("dynamic host step with no static hosts in env with protected target must require change, got %v", err)
	}
	d, err = protectedtarget.Decide(env, protectedtarget.Request{
		HasDynamicHosts: true,
		ChangeID:        "chg-dyn-prod",
	}, func(cid string, reqTargets []string) bool {
		return cid == "chg-dyn-prod" && slices.Equal(reqTargets, []string{"production"})
	})
	if err != nil || !d.NeedsChange || !slices.Equal(d.ProtectedTargets, []string{"production"}) {
		t.Fatalf("dynamic host step with approved production change should succeed, got d=%+v err=%v", d, err)
	}
}
