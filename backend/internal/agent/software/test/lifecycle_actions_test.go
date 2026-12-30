package software_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
)

func TestPolicyBoundServiceLifecycle(t *testing.T) {
	const unit = "fixture-application.service"
	state := "inactive"
	var mutations []string
	controller := software.NewSystemdControllerForTest("", func(_ context.Context, args ...string) ([]byte, error) {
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
	a := software.NewManagerForTest(transport.Options{}, "", nil, map[string]software.ServicePolicy{"fixture": {
		Application: "fixture", Unit: unit, RestartSeconds: 1,
	}}, controller, nil)
	for _, test := range []struct{ action, want string }{
		{"status", "inactive"}, {"start", "active"}, {"start", "active"},
		{"reload", "active"}, {"stop", "inactive"}, {"stop", "inactive"},
	} {
		state, err := a.ApplyLifecycle(t.Context(), "fixture", test.action)
		if err != nil || state != test.want {
			t.Fatalf("%s: state %q, error %v", test.action, state, err)
		}
	}
	for _, input := range []struct{ app, action string }{
		{"another-app", "start"}, {"fixture", "reload"}, {"fixture", "status extra-argument"},
	} {
		if _, err := a.ApplyLifecycle(t.Context(), input.app, input.action); err == nil {
			t.Fatalf("unexpected action: %+v", input)
		}
	}
	if !reflect.DeepEqual(mutations, []string{"start", "reload", "stop"}) {
		t.Fatalf("unexpected mutations: %v", mutations)
	}
}
