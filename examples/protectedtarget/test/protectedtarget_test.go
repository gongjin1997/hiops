package protectedtarget_test

import (
	"errors"
	"reflect"
	"testing"

	"hiops/examples/protectedtarget"
)

var env = protectedtarget.Environment{
	Targets: map[string]protectedtarget.Target{
		"production": {Name: "production", Protected: true},
		"staging":    {Name: "staging"},
	},
	DefaultTarget: "staging",
}

func approvedOnly(id string) bool { return id == "CHG-1" }

func TestDecideByActualHosts(t *testing.T) {
	prodHost := protectedtarget.Host{ID: "app-01", Target: "production"}
	stageHost := protectedtarget.Host{ID: "app-02", Target: "staging"}
	saltHost := protectedtarget.Host{ID: "salt-03"} // no target of its own
	cases := []struct {
		name string
		env  protectedtarget.Environment
		req  protectedtarget.Request
		want error
	}{
		// The cases from the audit: the request names another or no target.
		{"declared staging, host in production", env,
			protectedtarget.Request{DeclaredTarget: "staging", Hosts: []protectedtarget.Host{prodHost}}, protectedtarget.ErrTargetMismatch},
		{"declared target does not exist", env,
			protectedtarget.Request{DeclaredTarget: "nowhere", Hosts: []protectedtarget.Host{prodHost}}, protectedtarget.ErrUnknownTarget},
		{"nothing declared, host in production", env,
			protectedtarget.Request{Hosts: []protectedtarget.Host{prodHost}}, protectedtarget.ErrChangeRequired},
		{"one protected host among others", env,
			protectedtarget.Request{Hosts: []protectedtarget.Host{stageHost, prodHost}}, protectedtarget.ErrChangeRequired},
		{"change not approved", env,
			protectedtarget.Request{Hosts: []protectedtarget.Host{prodHost}, ChangeID: "CHG-2"}, protectedtarget.ErrChangeRequired},
		{"no hosts resolved", env, protectedtarget.Request{}, protectedtarget.ErrNoHosts},
		{"host on a target that does not exist", env,
			protectedtarget.Request{Hosts: []protectedtarget.Host{{ID: "x", Target: "gone"}}}, protectedtarget.ErrUnknownTarget},
		// Allowed.
		{"approved change", env,
			protectedtarget.Request{DeclaredTarget: "production", Hosts: []protectedtarget.Host{prodHost}, ChangeID: "CHG-1"}, nil},
		{"unprotected hosts", env,
			protectedtarget.Request{Hosts: []protectedtarget.Host{stageHost, saltHost}}, nil},
	}
	for _, c := range cases {
		_, err := protectedtarget.Decide(c.env, c.req, approvedOnly)
		if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: Decide = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestHostsWithoutTargetUseTheDefault(t *testing.T) {
	prodDefault := env
	prodDefault.DefaultTarget = "production"
	salt := []protectedtarget.Host{{ID: "salt-03"}}
	if _, err := protectedtarget.Decide(prodDefault, protectedtarget.Request{Hosts: salt}, approvedOnly); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("Salt host with a protected default target: %v, want ErrChangeRequired", err)
	}
	d, err := protectedtarget.Decide(prodDefault, protectedtarget.Request{Hosts: salt, ChangeID: "CHG-1"}, approvedOnly)
	if err != nil {
		t.Fatal(err)
	}
	want := protectedtarget.Decision{Targets: []string{"production"}, NeedsChange: true, ProtectedHits: []string{"salt-03"}}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("Decision = %+v, want %+v", d, want)
	}
}

func TestEnvironmentWideChangeApproval(t *testing.T) {
	strict := env
	strict.ChangeApprovalRequired = true
	stage := []protectedtarget.Host{{ID: "app-02", Target: "staging"}}
	if _, err := protectedtarget.Decide(strict, protectedtarget.Request{Hosts: stage}, approvedOnly); !errors.Is(err, protectedtarget.ErrChangeRequired) {
		t.Fatalf("environment requires changes: %v, want ErrChangeRequired", err)
	}
}
