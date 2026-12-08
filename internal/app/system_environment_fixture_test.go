package app

import (
	"encoding/json"
	"hiops/internal/httpx"
	"testing"
)

const testNativeAPI = httpx.LegacyPrefix + "/api/v1"

type testJSONRequest func(method, path, raw string, status int) map[string]any

func provisionEnvironmentMember(t *testing.T, request testJSONRequest, environment, username, name, password, role string) string {
	t.Helper()
	post := func(method, path string, body map[string]string, status int) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return request(method, testNativeAPI+path, string(raw), status)
	}
	credential := post("POST", "/accounts", map[string]string{"username": username, "name": name}, 201)
	account, _ := credential["account"].(map[string]any)
	id, _ := account["id"].(string)
	code, _ := credential["code"].(string)
	if id == "" || len(code) != 64 {
		t.Fatal("account provisioning did not return an ID and activation code")
	}
	post("POST", "/account/activate", map[string]string{"code": code, "password": password}, 200)
	post("PUT", "/system/environments/"+environment+"/members/"+id, map[string]string{"role": role}, 200)
	return id
}
