package legacyappmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelBasementTypedInputsAndVerifiedOutputPostgres(t *testing.T) {
	for _, form := range []string{"typed", "original-string", "literal"} {
		t.Run(form, func(t *testing.T) {
			f := newBasementFlowFixture(t)
			hosts := []document{
				{"hostName": basementFirstHost, "ip": basementFirstIP, "note": "A", "auth": "not-public"},
				{"hostName": basementSecondHost, "ip": basementSecondIP, "desc": "第二台"},
				{"hostName": basementFirstHost, "ip": basementFirstIP, "note": "重复保留原序"},
			}
			var source any = "${nodes}"
			values := []document{{"key": "nodes", "type": "hosts", "value": hosts}}
			if form == "original-string" {
				b, _ := json.Marshal(hosts)
				values[0]["value"], values[0]["type"] = string(b), "string"
			}
			if form == "literal" {
				hosts[0]["note"] = "${site}"
				values = []document{{"key": "site", "type": "string", "value": "lab \"A\""}}
				source = hosts
			}
			step := document{"stepType": "installBasement", "stepName": "batch", "type": "agent", "agentHosts": source, "outParam": "checked"}
			model := f.deploy("checked-"+form, []document{step, {"stepType": "startStep", "stepName": "tail"}}, values)
			f.until(func() bool { return len(f.targets) == 2 }, "host references did not resolve into two assignments")
			f.phases[basementFirstHost], f.phases[basementSecondHost] = "healthy", "healthy"
			f.until(func() bool { return f.read(modelJobFamily, model).string("status") == "success" }, "public entry did not accept the verified host list")
			view := f.read(modelJobFamily, model)
			if len(f.targets) != 2 || f.reports != 1 {
				t.Fatalf("duplicate node dispatched or reported: %v %d", f.targets, f.reports)
			}
			for _, p := range view.objects("inputParams") {
				if p.string("key") != "checked" {
					if _, ok := p["value"]; ok {
						t.Fatal("input parameter was published")
					}
					continue
				}
				raw, _ := json.Marshal(p)
				out := p.objects("value")
				if len(out) != 3 || p.string("name") != "checked" || out[2].string("note") != "重复保留原序" ||
					out[0].string("hostName") != basementFirstHost || out[1].string("desc") != "第二台" || strings.Contains(string(raw), "not-public") {
					t.Fatal("verified batch output", string(raw))
				}
				if form == "literal" && out[0].string("note") != "lab \"A\"" {
					t.Fatal("literal metadata did not resolve as JSON", out)
				}
				return
			}
			t.Fatal("host output missing")
		})
	}
}

func TestModelBasementRevokedBeforeDispatchPostgres(t *testing.T) {
	f := newBasementFlowFixture(t)
	steps := []document{{"stepType": "installBasement", "stepName": "install-before-revoke", "type": "agent", "agentHosts": []document{{"hostName": basementFirstHost, "ip": basementFirstIP}}}, {"stepType": "startStep", "stepName": "tail"}}
	job := f.deploy("revoked before target selection", steps, nil)
	f.allowed = false
	f.tick()
	if f.read(modelJobFamily, job).string("status") != "fail" || f.read(taskFamily, f.task(job, "installBasement")).string("status") != "fail" ||
		len(f.targets) != 0 || f.read(taskFamily, f.task(job, "startStep")).string("status") != "create" || f.runtime(job).pendingTask.Valid {
		t.Fatal("revoked model advanced or left a pending target")
	}
}
