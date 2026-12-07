package legacyappmodel

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
)

func TestModelEC2StepParameters(t *testing.T) {
	saved := document{"stepType": "createHedsEC2", "ec2TempId": "owned-template", "hostNumber": 2, "isE4x": true, "outParam": "hosts"}
	inline := document{"stepType": "createHedsEC2", "nonEc2TempId": true, "isE4X": false, "outParam": "hosts",
		"hostNumber": "${count}", "imageVolumes": "${disks}", "extend_param": `{"volumeType":"${type}"}`, "noMinion": true}
	for _, step := range []document{saved, inline, {"stepType": "newCreateHedsEC2", "isE4X": true, "outParam": "hosts"}} {
		if err := validateModelEC2Step(step); err != nil {
			t.Fatal("valid original step failed", err)
		}
	}
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"stepType", "createEcs"}, {"ec2TempId", "default"}, {"hostNumber", 0}, {"hostNumber", 101},
		{"hostNumber", 1.2}, {"isE4x", "unknown"}, {"noMinion", 1}, {"outParam", "bad output"},
		{"isE4X", false}, {"ec2TempId", "foreign/template"},
	} {
		step := maps.Clone(saved)
		step[tc.key] = tc.value
		if err := validateModelEC2Step(step); !errors.Is(err, errModelEC2Input) {
			t.Errorf("invalid value for %s accepted: %v", tc.key, err)
		}
	}
	invalid := maps.Clone(inline)
	invalid["volumes"] = `{"unexpected":true}`
	if err := validateModelEC2Step(invalid); !errors.Is(err, errModelEC2Input) {
		t.Fatal("expected array volume validation", err)
	}
}

func TestModelEC2ResolveOriginalAndOwnedParameters(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	s := service{db: db}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	seed := func(family, id string, value document) {
		t.Helper()
		if err := saveDocument(ctx, tx, family, id, value); err != nil {
			t.Fatal(err)
		}
	}
	const app = "env-a"
	template := document{"templateName": "fixture", "createdAppid": app, "enterprise": "fixture-enterprise", "appid": "cloud-app",
		"projectId": "owned-project", "account": "owned-account", "accountName": "owned-display", "flavor": "owned-flavor",
		"imageId": "owned-image", "securityArea": "area-a", "region": "hc_region-a", "availabilityZone": "az-a", "number": "9", "alias": "owned-alias"}
	seed(ec2Family, "owned-template", template)
	foreign := maps.Clone(template)
	foreign["createdAppid"] = "env-b"
	seed(ec2Family, "foreign-template", foreign)
	job := document{"appId": app, "jobId": "job-a", "amId": "model-a", "subscribeId": "sub-a", "subSubscribeId": "child-a"}
	work := runtimeWork{appID: app, inputs: map[string]document{"count": {"value": "2"}}}
	saved := document{"stepType": "createHedsEC2", "ec2TempId": "owned-template", "hostNumber": 2, "isE4x": true,
		"outParam": "machines", "project_id": "caller-cloud", "alias": "caller-alias", "authorization": "unused-fixture-secret"}
	resolved, err := s.resolveModelEC2Step(ctx, tx, app, job, nil, work, saved)
	if err != nil || !resolved.IsE4x || resolved.NoMinion || resolved.Original.string("ec2TempId") != "owned-template" ||
		resolved.Original["authorization"] != nil || resolved.Compute.string("taskName") != "appDeploy_job-a" ||
		resolved.Compute.string("subscribe_id") != "sub-a" || resolved.Compute.string("sub_subscribe_id") != "child-a" {
		t.Fatal("wrong saved step or job metadata", err)
	}
	shape, err := buildEC2Task(ctx, tx, app, resolved.Compute)
	if err != nil || shape.string("number") != "2" || shape.string("projectId") != "owned-project" || shape.string("alias") != "owned-alias" {
		t.Fatal("template lookup did not use trusted group ownership and number override", err)
	}
	resolved.Compute["id"] = "foreign-template"
	if _, err := buildEC2Task(ctx, tx, app, resolved.Compute); err == nil {
		t.Fatal("foreign saved template accepted")
	}

	seed(modelFamily, "model-a", document{"appId": app, "assAmIds": []string{"source_model"}})
	seed(modelJobFamily, "source-job", document{"appId": app, "amId": "source_model", "groupId": "run-a", "status": "success",
		"inputParams": []document{{"key": "flavor", "type": "string", "value": "shared-flavor"}}})
	seed(modelJobFamily, "foreign-job", document{"appId": "env-b", "amId": "source_model", "groupId": "run-a", "status": "success",
		"inputParams": []document{{"key": "flavor", "type": "string", "value": "foreign-flavor"}}})
	run := document{"appId": app, "id": "run-a", "groupMembers": []any{map[string]any{"jobId": "source-job"}, map[string]any{"jobId": "foreign-job"}}}
	work.inputs["image"] = document{"type": "string", "value": "private-image"}
	work.inputs["size"] = document{"type": "string", "value": "20"}
	work.inputs["region"] = document{"type": "string", "value": "hc_region-a"}
	inline := document{"stepType": "newCreateHedsEC2", "nonEc2TempId": true, "hostNumber": "${count}", "isE4X": false, "noMinion": true,
		"outParam": "machines", "alias": `"vm-${count}"`, "flavor": "${source_model.flavor}", "flavorType": "ignored", "bizType": "fixture-biz",
		"image_id": "${image}", "security_area": "area-a", "az": "az-a", "appid": "cloud-app", "project_id": "owned-project",
		"enterprise": "fixture-enterprise", "account": "owned-account", "accountName": "owned-display",
		"volumes": []any{map[string]any{"size": "${size}"}}, "extend_param": `{"volumeType":"${source_model.flavor}"}`}
	resolved, err = s.resolveModelEC2Step(ctx, tx, app, job, run, work, inline)
	if err != nil || resolved.IsE4x || !resolved.NoMinion || !reflect.DeepEqual(resolved.Original, inline) ||
		resolved.Original["volumes"].([]any)[0].(map[string]any)["size"] != "${size}" {
		t.Fatal("wrong inline step or original values mutated", err)
	}
	shape, err = buildEC2Task(ctx, tx, app, resolved.Compute)
	if err != nil || shape.string("imageId") != "private-image" || shape.string("flavor") != "shared-flavor" ||
		shape.string("alias") != "vm-2" || shape.string("flavorType") != "fixture-biz" || shape.string("region") != "hc_region-a" ||
		shape["volumes"].([]any)[0].(document).string("size") != "20" || shape["extendParam"].(document).string("volumeType") != "shared-flavor" {
		t.Fatal("wrong resolved inline parameters", err)
	}
	if _, err := s.resolveModelEC2Step(ctx, tx, app, job, document{"id": "run-a", "appId": "env-b"}, work, inline); err == nil {
		t.Fatal("foreign run supplied EC2 inputs")
	}
}

func TestModelEC2HostOutputsHideCredentials(t *testing.T) {
	instance := document{"id": "instance-1", "host_name": "fixture-host", "ip_address": "192.0.2.4", "password": "synthetic-secret", "providerPhase": "ready"}
	receipt := document{"id": "receipt-1", "appId": "app-1", "number": "1", "ec2List": []document{instance}}
	hosts, err := modelEC2Hosts(receipt)
	want := []document{{"hostName": "fixture-host", "ip": "192.0.2.4", "ec2TaskId": "receipt-1"}}
	if err != nil || !reflect.DeepEqual(hosts, want) {
		t.Fatal("EC2 host projection failed", err)
	}
	params := modelEC2Outputs("machines", hosts)
	got, err := controlHosts(params["machines"])
	if err != nil || !reflect.DeepEqual(got, want) || len(params) != 4 || params["machines_hostName"].string("value") != "fixture-host" ||
		params["machines_ip"].string("value") != "192.0.2.4" || params["machines_hostStr"].string("value") != "fixture-host 192.0.2.4" {
		t.Fatal("original output shape cannot be consumed by the ELB resolver", err)
	}
	encoded, err := json.Marshal(params)
	if err != nil || strings.Contains(string(encoded), "synthetic-secret") {
		t.Fatal("raw machine authentication entered outputs")
	}
	receipt["number"] = "2"
	if _, err := modelEC2Hosts(receipt); err == nil {
		t.Fatal("partial success returned usable backends")
	}
	receipt["ec2List"] = []document{instance, instance}
	if _, err := modelEC2Hosts(receipt); err == nil {
		t.Fatal("duplicate success returned usable backends")
	}
	receipt["number"] = "1"
	receipt["ec2List"] = []document{instance}
	instance["providerPhase"] = "provision"
	if _, err := modelEC2Hosts(receipt); err == nil {
		t.Fatal("unfinished receipt returned usable backends")
	}
}
