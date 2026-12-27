package software_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"hiops/internal/agent/software"
)

func TestPolicyBoundServiceLifecycle(t *testing.T) {
	const unit = "fixture-application.service"
	state := "inactive"
	var mutations []string
	controller := newSystemd("", func(_ context.Context, args ...string) ([]byte, error) {
		if args[len(args)-1] != unit {
			t.Fatalf("unexpected local unit: %v", args)
		}
		switch action := args[3]; action {
		case "show":
			return []byte(fmt.Sprintf("Id=%s\nLoadState=loaded\nActiveState=%s\n", unit, state)), nil
		case "start", "reload":
			state = "active"
			mutations = append(mutations, action)
		case "stop":
			state = "inactive"
			mutations = append(mutations, action)
		default:
			t.Fatalf("unexpected local action: %v", args)
		}
		return nil, nil
	})
	key := serviceKey{Application: "fixture", Environment: "staging"}
	a := software.NewManagerForTest(Options{}, "", nil, map[serviceKey]servicePolicy{key: {
		Application: key.Application, Environment: key.Environment, Unit: unit, RestartSeconds: 1,
	}}, controller, nil)
	for _, test := range []struct{ action, want string }{
		{"status", "inactive"}, {"start", "active"}, {"start", "active"},
		{"reload", "active"}, {"stop", "inactive"}, {"stop", "inactive"},
	} {
		state, err := a.ApplyLifecycle(t.Context(), key.Application, key.Environment, test.action)
		if err != nil || state != test.want {
			t.Fatalf("%s: state %q, error %v", test.action, state, err)
		}
	}
	for _, input := range []struct{ app, env, action string }{
		{"another-app", "staging", "start"}, {"fixture", "production", "start"},
		{"fixture", "staging", "reload"}, {"fixture", "staging", "status extra-argument"},
	} {
		if _, err := a.ApplyLifecycle(t.Context(), input.app, input.env, input.action); err == nil {
			t.Fatalf("unexpected action: %+v", input)
		}
	}
	if !reflect.DeepEqual(mutations, []string{"start", "reload", "stop"}) {
		t.Fatalf("unexpected mutations: %v", mutations)
	}
}
