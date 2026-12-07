package platform

import "testing"

func TestNativeEnvironmentOperationAliases(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	reader := grantProjectionUser(t, h, admin, "main", "env-alias-reader", "viewer")
	viewer := loginProjectionUser(t, h, reader.Username)
	other := createProjectionEnvironment(t, h, admin, "独立验收环境")
	operations := []struct{ method, path string }{
		{"GET", "/operation-risk"}, {"POST", "/operation-risk"},
		{"PUT", "/operation-risk/policy/basicom.sendfile"}, {"POST", "/operation-risk/order/decision"},
		{"POST", "/node-lifecycle"}, {"GET", "/node-lifecycle/request"},
		{"GET", "/nodes/node/managed-files"}, {"POST", "/nodes/node/provision"},
		{"GET", "/nodes/node/provision/request"}, {"PUT", "/nodes/node/peer-permits"},
		{"DELETE", "/nodes/node/peer-permits"}, {"GET", "/peer-probes/request"},
	}
	for _, scope := range []string{"environments", "projects"} {
		prefix := testNativeAPI + "/" + scope + "/"
		for _, op := range operations {
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, nil, 401, nil)
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, viewer, 403, nil)
			identityRequest(t, h, op.method, prefix+other+op.path, nil, viewer, 404, nil)
		}
	}
	request := riskOrderInput{Operation: riskSendFile, Resource: "alias-artifact", Reason: "测试审批单归属"}
	var receipt struct{ ProcessNumber string }
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/operation-risk", request, admin, 201, &receipt)
	if receipt.ProcessNumber == "" {
		t.Fatal("missing order id")
	}
	var list struct {
		Orders []struct{ ProcessNumber string }
	}
	identityRequest(t, h, "GET", testNativeAPI+"/projects/main/operation-risk", nil, admin, 200, &list)
	if len(list.Orders) != 1 || list.Orders[0].ProcessNumber != receipt.ProcessNumber {
		t.Fatal("expected the same environment order through the historical URL", list)
	}
}
