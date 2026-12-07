package legacyappmodel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func modelEC2PostFixture() document {
	return document{"id": "receipt-owner", "appId": "owner", "createdBy": "trusted-account", "taskId": "task-owner",
		"enterprise": "enterprise", "account": "account", "projectId": "project", "accountName": "account-name",
		"securityArea": "area-a", "number": "2", "ec2List": []document{
			{"id": "instance-a", "host_name": "fixture-a", "ip_address": "192.0.2.11", "providerPhase": "ready", "password": "synthetic-secret"},
			{"id": "instance-b", "host_name": "fixture-b", "ip_address": "192.0.2.12", "providerPhase": "ready"},
		}}
}

func TestModelEC2TenantWriteAndOriginalReadback(t *testing.T) {
	ctx := t.Context()
	db := modelDB(t)
	s := service{db: db}
	receipt := modelEC2PostFixture()
	stamp := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	write := func(current document, at time.Time) error {
		tx, err := s.lockWrites(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := saveModelEC2Tenants(ctx, tx, "owner", "trusted-account", "job-owner", "task-owner", current, true, at); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := write(receipt, stamp); err != nil {
		t.Fatal(err)
	}
	if err := write(receipt, stamp.Add(time.Minute)); err != nil {
		t.Fatal("repeating the transition must preserve the first record", err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'recordKind'=$2`, tenantFamily, modelEC2TenantKind).Scan(&count); err != nil || count != 2 {
		t.Fatal("tenant hosts were duplicated or written to the wrong family", count, err)
	}
	foreign := maps.Clone(receipt)
	foreign["appId"] = "foreign"
	if err := write(foreign, stamp); !errors.Is(err, errModelEC2Input) {
		t.Fatal("cross-environment tenant receipt passed", err)
	}
	rebind := maps.Clone(receipt)
	instances := receipt["ec2List"].([]document)
	changed := maps.Clone(instances[0])
	changed["ip_address"] = "192.0.2.50"
	rebind["ec2List"] = []document{changed, instances[1]}
	if err := write(rebind, stamp); err == nil {
		t.Fatal("a contradictory receipt replaced an existing host record")
	}

	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	hosts := call("POST", TenantPrefix+"/queryTenatDatas", "owner", `{"enterpriseId":"enterprise","account":"account","projectId":"project"}`, "200").objects("data")
	if len(hosts) != 2 || len(call("POST", TenantPrefix+"/queryTenatDatas", "foreign", `{}`, "200").objects("data")) != 0 {
		t.Fatal("original tenant query did not read its own host receipts")
	}
	for _, host := range hosts {
		detail := objectField(host, "hostObj")
		if host.string("hostType") != "e4xMode" || host.string("createTime") != stamp.Format(timeFormat) ||
			host.string("ec2TaskId") != "receipt-owner" || len(detail) != 4 || detail["password"] != nil {
			t.Fatal("unexpected tenant host projection")
		}
	}
	query := `{"enterpriseId":"enterprise","projectId":"project","account":"account"}`
	denied := call("POST", TenantPrefix+"/createSubTenant", "owner", query, "201")
	if !strings.Contains(fmt.Sprint(denied), "不存在唯一匹配的租户配置") {
		t.Fatal("host records were treated as provisioning configuration", denied)
	}
	profile := `"enterpriseId":"enterprise","enterpriseName":"enterprise-name","projectId":"project","projectName":"project-name","account":"account","accountName":"account-name","region":"region","regionName":"region-name","azone":"az","azName":"az-name","securityAreaName":"area-name","securityArea":"area-a","flavorType":"type","flavor":"flavor","imageId":"image","number":2,"alias":"alias","imageVolumes":[{"volume_size":30,"volume_category":"fast"}]`
	profile = "{" + profile + ",\"e4xObject\":{" + profile + "}}"
	created := call("POST", TenantPrefix+"/saveTenatDatas", "owner", profile, "200")
	profileID := objectField(created, "data").string("tenantId")
	found := call("POST", TenantPrefix+"/queryTenatDatas", "owner", fmt.Sprintf(`{"tenantId":%q}`, profileID), "200").objects("data")
	if profileID == "" || len(found) != 1 || found[0].string("alias") != "alias" || found[0].string("recordKind") != "" {
		t.Fatal("ordinary configuration API no longer resolves its own record")
	}
	unavailable := call("POST", TenantPrefix+"/createSubTenant", "owner", query, "201")
	if !strings.Contains(fmt.Sprint(unavailable), "未配置租户云主机申请提供方") {
		t.Fatal("configuration selection became ambiguous after host write", unavailable)
	}
	call("POST", TenantPrefix+"/modifyTenatDatas", "owner", fmt.Sprintf(`{"tid":%q,"enterpriseId":"enterprise","projectId":"project","account":"account"}`, hosts[0].string("tenantId")), "201")
}

func TestModelEC2ManagedNodesWaitReadyAndRevoke(t *testing.T) {
	ctx := t.Context()
	receipt := modelEC2PostFixture()
	var calls []string
	guardCalls, stage := 0, 0
	s := service{resourceAgent: func(_ context.Context, input ResourceAgentWork) (ResourceAgentReceipt, error) {
		calls = append(calls, input.InstanceID+"/"+input.Action)
		if input.AppID != "owner" || input.Actor != "trusted-account" || input.OrderID != "job-owner" || input.TaskID != "task-owner" || input.Attempt < 1 ||
			input.Action == "status" && input.ExpectedNodeID != "node-"+input.InstanceID {
			t.Fatal("wrong registered node request", input)
		}
		status, state := "succeeded", "active"
		if stage == 0 && input.InstanceID == "instance-b" || stage == 2 && input.InstanceID == "instance-b" {
			status, state = "queued", ""
		}
		return ResourceAgentReceipt{Status: status, State: state, NodeID: "node-" + input.InstanceID, WorkID: "work-" + input.InstanceID + "-" + input.Action,
			HostName: input.HostName, Address: input.Address}, nil
	}}
	observe := func(compute document, guard func(context.Context) (bool, error)) ([]resourceAgentNode, bool, bool, error) {
		return s.observeModelEC2Nodes(ctx, "owner", "trusted-account", "job-owner", "task-owner", compute, guard)
	}
	allow := func(context.Context) (bool, error) { guardCalls++; return true, nil }
	for stage = 0; stage < 4; stage++ {
		nodes, ready, failed, err := observe(receipt, allow)
		if err != nil || failed || ready != (stage == 3) || len(nodes) != 2 {
			t.Fatal("wrong node progress", stage, ready, failed, err)
		}
		receipt["agentNodes"] = nodes
	}
	want := []string{"instance-a/start", "instance-b/start", "instance-a/status", "instance-b/start", "instance-b/status", "instance-b/status"}
	if !reflect.DeepEqual(calls, want) || guardCalls != len(want) {
		t.Fatal("work moved past a wait, repeated a confirmed node, or bypassed its guard", calls, guardCalls)
	}
	partial := modelEC2PostFixture()
	partial["ec2List"] = partial["ec2List"].([]document)[:1]
	if _, _, _, err := observe(partial, allow); !errors.Is(err, errModelEC2Input) || len(calls) != len(want) {
		t.Fatal("a partial receipt reached a node", err)
	}

	guardCalls, calls = 0, nil
	nodes, ready, failed, err := observe(modelEC2PostFixture(), func(context.Context) (bool, error) {
		guardCalls++
		return guardCalls == 1, nil
	})
	if err != nil || ready || failed || guardCalls != 2 || !reflect.DeepEqual(calls, []string{"instance-a/start"}) ||
		nodes[0].Phase != "verify" || nodes[1].Status != "waiting-approval" {
		t.Fatal("revocation after the first node allowed more work or lost the earlier receipt", calls, err)
	}
	guardFailure := errors.New("guard stopped")
	_, ready, failed, err = observe(modelEC2PostFixture(), func(context.Context) (bool, error) { return false, guardFailure })
	if !errors.Is(err, guardFailure) || ready || failed || len(calls) != 1 {
		t.Fatal("a failed guard allowed a node action", err)
	}
}
