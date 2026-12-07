package legacyappmodel

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelCloudAccountQuery(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_iamaccount','mine','{"appId":"owner","enterprise":"e","project":"p","account":"a","secret":"hidden","sealedSecret":"hidden","token":"hidden"}'),
('dp_iamaccount','theirs','{"appId":"foreign","enterprise":"e","project":"p","account":"a"}'),
('dp_iamaccount','another','{"appId":"owner","enterprise":"other","project":"p","account":"b"}')`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	path := CloudAccountPrefix + "/query"
	out := call("POST", path, "owner", `{"enterprise":"e","project":"p","account":"a","pageNum":1,"pageSize":1}`, "200")
	accounts := out.objects("data")
	if out["total"] != float64(1) || len(accounts) != 1 || accounts[0].string("id") != "mine" ||
		accounts[0].string("secret") != "******" || strings.Contains(fmt.Sprint(out), "hidden") {
		t.Fatal(out)
	}
	out = call("POST", path, "foreign", `{"id":"mine"}`, "200")
	if len(out.objects("data")) != 0 || !IsRead(httptest.NewRequest("POST", path, nil)) {
		t.Fatal(out)
	}
}

func TestAppModelManualCloudAccountLifecycle(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	key := strings.Repeat("19", 32)
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, legacyobject.ObjectStore{}, key)
	call := appDeployFixture(t, mux)
	const path = CloudAccountPrefix
	const create = `{"useCommission":false,"appId":"outside","enterprise":"enterprise","project":"project","account":"manual","secret":"first-fixture"}`
	call("POST", path+"/save", "owner", strings.Replace(create, "false", "true", 1), "201")
	result := call("POST", path+"/save", "owner", create, "200")
	account := objectField(result, "data")
	id := account.string("id")
	if id == "" || account.string("appId") != "owner" || account.string("secret") != "******" || strings.Contains(fmt.Sprint(result), "first-fixture") {
		t.Fatal("unexpected account view")
	}
	call("POST", path+"/save", "owner", create, "201")
	readSealed := func(value string) {
		t.Helper()
		var sealed string
		var raw string
		if err := db.QueryRow(`SELECT payload->>'sealedSecret',payload::text FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, cloudAccountFamily, id).Scan(&sealed, &raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, value) {
			t.Fatal("credential stored unencrypted")
		}
		decoded, err := base64.StdEncoding.DecodeString(sealed)
		if err != nil {
			t.Fatal(err)
		}
		recovered, err := legacyobject.OpenCredential(key, cloudCredentialOwner("owner", id), decoded)
		if err != nil || recovered != value {
			t.Fatal("credential did not round trip")
		}
		if _, err = legacyobject.OpenCredential(key, cloudCredentialOwner("foreign", id), decoded); err == nil {
			t.Fatal("credential opened under wrong application")
		}
	}
	readSealed("first-fixture")
	update := fmt.Sprintf(`{"id":%q,"useCommission":"false","account":"manual","projectName":"名称","secret":"******"}`, id)
	call("POST", path+"/update", "foreign", update, "201")
	call("POST", path+"/update", "owner", update, "200")
	readSealed("first-fixture")
	call("POST", path+"/update", "owner", strings.Replace(update, "******", "second-fixture", 1), "200")
	readSealed("second-fixture")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload)
VALUES ('dp_ec2template','reference','{"createdAppid":"owner","enterprise":"enterprise","projectId":"project","account":"manual"}')`); err != nil {
		t.Fatal(err)
	}
	target := fmt.Sprintf(`{"id":%q}`, id)
	call("POST", path+"/delete", "owner", target, "201")
	if _, err := db.Exec(`DELETE FROM liveops_deployment_doc WHERE family='dp_ec2template' AND id='reference'`); err != nil {
		t.Fatal(err)
	}
	call("POST", path+"/delete", "foreign", target, "201")
	call("POST", path+"/delete", "owner", target, "200")
	if rows := call("POST", path+"/query", "owner", target, "200").objects("data"); len(rows) != 0 {
		t.Fatal("deleted account still listed")
	}
}
