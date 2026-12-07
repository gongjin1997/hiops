package legacyappmodel

import "testing"

func TestELBCreateStagesWaitForFirstVIPAndRetainIDs(t *testing.T) {
	step := runtimeELBCreateStep{Input: &ELBCreateInput{TaskID: "step", Listeners: []ELBCreateListener{{Name: "first"}, {Name: "second"}}}}
	for _, row := range []struct {
		operation    ELBCreateOperation
		index        int
		lb, listener string
		result       ELBCreateReceipt
	}{
		{ELBCreateLoadBalancer, 0, "", "", ELBCreateReceipt{ID: "balancer"}},
		{ELBCreateListenerOperation, 0, "balancer", "", ELBCreateReceipt{ID: "first-listener"}},
		{ELBCreateServerGroup, 0, "balancer", "first-listener", ELBCreateReceipt{ID: "first-group"}},
		{ELBCreateGetVIP, 0, "balancer", "first-listener", ELBCreateReceipt{VIP: "192.0.2.17"}},
		{ELBCreateListenerOperation, 1, "balancer", "", ELBCreateReceipt{ID: "second-listener"}},
		{ELBCreateServerGroup, 1, "balancer", "second-listener", ELBCreateReceipt{ID: "second-group"}},
	} {
		next, _, due := step.next()
		if !due || next.Operation != row.operation || next.Progress.ListenerIndex != row.index ||
			next.Progress.LoadBalancerID != row.lb || next.Progress.ListenerID != row.listener {
			t.Fatalf("operation selection did not match phase %v", row.operation)
		}
		if row.operation == ELBCreateGetVIP && step.accept(next, ELBCreateReceipt{VIP: ""}) {
			t.Fatal("empty VIP advanced the listener sequence")
		}
		if !step.accept(next, row.result) {
			t.Fatalf("owned result did not advance phase %v", row.operation)
		}
	}
	if _, _, due := step.next(); due || step.Progress.VIP != "192.0.2.17" ||
		step.Progress.Listeners[0].GroupID != "first-group" || step.Progress.Listeners[1].GroupID != "second-group" {
		t.Fatal("completed graph lost its accepted stages")
	}
}

func TestELBCreateOnlyLoadBalancerAndReusedPorts(t *testing.T) {
	empty, err := parseELBCreateListeners([]document{})
	if err != nil || empty == nil {
		t.Fatal("the original permits an explicit empty listener list", err)
	}
	if _, err := parseELBCreateListeners(nil); err == nil {
		t.Fatal("missing listener declaration")
	}
	step := runtimeELBCreateStep{Input: &ELBCreateInput{Listeners: empty}}
	call, _, ok := step.next()
	if !ok || call.Operation != ELBCreateLoadBalancer || !step.accept(call, ELBCreateReceipt{ID: "lb-only"}) {
		t.Fatal("empty-listener model did not create its load balancer")
	}
	if _, _, ok = step.next(); ok || step.Progress.VIP != "" {
		t.Fatal("empty-listener model polled or supplied a VIP")
	}
	step.Input.Listeners = []ELBCreateListener{{ListenerPort: 443}, {ListenerPort: 443}, {ListenerPort: 8443}, {ListenerPort: 443}}
	step.Progress.Listeners = []runtimeELBCreateListener{{ID: "first", GroupID: "first-group"}}
	step.reuseListenerPorts()
	call, _, _ = step.next()
	if call.Operation != ELBCreateGetVIP {
		t.Fatal("first listener must wait for its VIP")
	}
	if !step.accept(call, ELBCreateReceipt{VIP: "786"}) || step.Progress.VIP != "786" {
		t.Fatal("original scalar VIP was not preserved")
	}
	step.reuseListenerPorts()
	call, _, _ = step.next()
	if len(step.Progress.Listeners) != 2 || step.Progress.Listeners[1] != step.Progress.Listeners[0] || call.Operation != ELBCreateListenerOperation || call.Progress.ListenerIndex != 2 {
		t.Fatal("existing port was not reused before the next distinct listener")
	}
	step.Progress.Listeners = append(step.Progress.Listeners, runtimeELBCreateListener{ID: "second", GroupID: "second-group"})
	step.reuseListenerPorts()
	if _, _, ok := step.next(); ok || len(step.Progress.Listeners) != 4 || step.Progress.Listeners[3].ID != "first" {
		t.Fatal("non-adjacent reuse did not complete the job")
	}
}
