package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"liveops/internal/legacyconfigcenter"
)

func TestAppModelOpenServiceLifecycle(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','local','{"appId":"owner"}'),('ops_configlabel_t','private','{"appId":"foreign"}');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	modelID := call("POST", Prefix+"/save", "owner",
		`{"amName":"开通服务","amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"startStep","stepName":"开通"}]}`, "200").string("data")
	body := fmt.Sprintf(`{"serverName":"验收目录","serverCode":"sample","appModelID":%q,"configID":"local","machineInfo":{"region":"region","secret":"drop-fixture"},"accountInfo":[{"account":"connection","secret":"drop-fixture"}]}`, modelID)
	const prefix = OpenServicePrefix
	call("POST", prefix+"/addOpenServer", "foreign", body, "201")
	call("POST", prefix+"/addOpenServer", "owner", strings.Replace(body, "local", "private", 1), "201")
	row := objectField(call("POST", prefix+"/addOpenServer", "owner", body, "200"), "data")
	id := row.string("modeId")
	if len(id) != 32 || row.string("appId") != "owner" || strings.Contains(fmt.Sprint(row), "drop-fixture") {
		t.Fatal("incorrect document")
	}
	call("POST", prefix+"/addOpenServer", "owner", body, "201")
	edit := fmt.Sprintf(`{"modeId":%q,%s`, id, strings.TrimPrefix(strings.Replace(body, "验收目录", "改名", 1), "{"))
	call("POST", prefix+"/addOpenServer", "owner", edit, "200")
	if found := call("POST", prefix+"/queryServerName", "owner", `{"serverCode":"sample"}`, "200").objects("data"); len(found) != 1 || found[0].string("serverName") != "改名" {
		t.Fatal(found)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','running','{"appId":"owner","serverCode":"sample","status":"running"}');`); err != nil {
		t.Fatal(err)
	}
	target := fmt.Sprintf(`{"modeId":%q}`, id)
	call("POST", prefix+"/delOpenServer", "owner", target, "201")
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"success"')
 WHERE family='op_service_t' AND id='running';`); err != nil {
		t.Fatal(err)
	}
	call("POST", prefix+"/delOpenServer", "foreign", target, "201")
	call("POST", prefix+"/delOpenServer", "owner", target, "200")
	if found := call("POST", prefix+"/queryOpenServer", "owner", `{}`, "200").objects("data"); len(found) != 0 {
		t.Fatal(found)
	}
}
