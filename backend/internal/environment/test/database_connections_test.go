package environment_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func connectionPath(env string) string {
	return "/api/v1/environments/" + env + "/database-connections"
}

func localConnection(t *testing.T, h *sampleproduct.ClusterHarness, name string) (dbconn.DatabaseConnectionInput, string) {
	t.Helper()
	raw, user, pass, schema := h.PGTargetSchema()
	u, err := url.Parse(strings.TrimPrefix(raw, "jdbc:"))
	if err != nil || u.Hostname() != "127.0.0.1" || pass == "" {
		t.Fatal("requires private loopback PostgreSQL fixture")
	}
	port, _ := strconv.Atoi(u.Port())
	return dbconn.DatabaseConnectionInput{Name: name, DBName: strings.TrimPrefix(u.Path, "/"), Password: pass, Config: dbconn.Config{
		Host: u.Hostname(), Port: port, Username: user, Settings: []dbconn.Setting{{Key: "sslmode", Value: "disable"}, {Key: "currentSchema", Value: schema}, {Key: "connect_timeout", Value: "3"}},
	}}, schema
}

func databaseRequest(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, want int, out any) []byte {
	t.Helper()
	resp := h.DoRaw(method, path, body, map[string]string{httpx.IdempotencyKeyHeader: store.UID()})
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		var safe struct {
			Error struct {
				Code    string
				Details struct{ Fields []struct{ Field string } }
			}
		}
		_ = json.Unmarshal(raw, &safe)
		t.Fatalf("%s %s HTTP %d, want %d, code=%s fields=%v", method, path, resp.StatusCode, want, safe.Error.Code, safe.Error.Details.Fields)
	}
	u, _ := url.Parse(h.DSN)
	pass, _ := u.User.Password()
	if pass != "" && bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte("fixture-not-a-secret")) || bytes.Contains(raw, []byte("postgres://")) {
		t.Fatal("credential leaked in response")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		t.Fatal("response decode failed")
	}
	return raw
}

func TestD26DatabaseManagementPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	path := connectionPath(env)
	in, _ := localConnection(t, h, "  订单-Db  ")
	h.AllowLocalOutbound()
	var detail dbconn.DatabaseConnectionDetail
	raw := databaseRequest(t, h, "POST", path, in, 201, &detail)
	if detail.ID == "" || detail.Revision != 1 || !detail.HasPassword || detail.Name != "订单-Db" || detail.LastTest != nil || bytes.Contains(raw, []byte(`"password"`)) {
		t.Fatal("invalid created detail")
	}
	single := path + "/" + detail.ID
	probe := func(rev int64, want string) {
		t.Helper()
		var result dbconn.DatabaseConnectionTest
		databaseRequest(t, h, "POST", single+"/test", map[string]any{"revision": rev}, 200, &result)
		if result.Status != want || result.RequestID == "" || result.Time.IsZero() || result.Revision != rev {
			t.Fatalf("probe %d unexpected status: %s", rev, result.Status)
		}
		var got dbconn.DatabaseConnectionDetail
		databaseRequest(t, h, "GET", single, nil, 200, &got)
		if got.LastTest == nil || got.LastTest.RequestID != result.RequestID || got.Revision != rev {
			t.Fatal("probe receipt not persisted")
		}
	}
	probe(1, "success")
	in.Name = "订单-db"
	if !bytes.Contains(databaseRequest(t, h, "POST", path, in, 422, nil), []byte(`"field":"name"`)) {
		t.Fatal("duplicate field")
	}
	var other dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "POST", connectionPath("main"), in, 201, &other)
	databaseRequest(t, h, "GET", connectionPath("main")+"/"+detail.ID, nil, 404, nil)
	databaseRequest(t, h, "POST", connectionPath("main")+"/"+detail.ID+"/test", map[string]int{"revision": 1}, 404, nil)
	changed := in
	changed.Password = ""
	changed.Revision = 1
	changed.Port = 1
	if !bytes.Contains(databaseRequest(t, h, "PUT", single, changed, 422, nil), []byte(`"field":"password"`)) {
		t.Fatal("attempted to redirect a saved secret")
	}
	original := in.Password
	in.Revision = 1
	in.Name = "改名"
	in.Password = ""
	databaseRequest(t, h, "PUT", single, in, 200, &detail)
	if detail.Revision != 2 || detail.LastTest != nil {
		t.Fatal("test not cleared")
	}
	probe(2, "success")
	databaseRequest(t, h, "PUT", single, in, 409, nil)
	databaseRequest(t, h, "POST", single+"/test", map[string]int{"revision": 1}, 409, nil)
	databaseRequest(t, h, "POST", single+"/test", map[string]any{"revision": 2, "password": "fixture-not-a-secret"}, 400, nil)
	in.Revision = 2
	in.Password = "fixture-not-a-secret"
	databaseRequest(t, h, "PUT", single, in, 200, nil)
	probe(3, "failed")
	in.Revision = 3
	in.Password = original
	databaseRequest(t, h, "PUT", single, in, 200, nil)
	probe(4, "success")
	var sealed []byte
	if err := h.DB.QueryRow("SELECT sealed FROM env_database_connections WHERE id=$1", detail.ID).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte(original)) || bytes.Contains(sealed, []byte(in.Host)) {
		t.Fatal("expected encrypted storage")
	}
	if _, err := h.DB.Exec("UPDATE env_database_connections SET sealed=$1 WHERE environment_id='main'", sealed); err != nil {
		t.Fatal(err)
	}
	if _, err := dbconn.Lookup(t.Context(), h.DB, strings.Repeat("7c", 32), "main", other.ID); err == nil {
		t.Fatal("ciphertext transplant accepted")
	}
	var n int
	if err := h.DB.QueryRow("SELECT count(*) FROM audit_env_events WHERE action LIKE 'environment.database_connection.%' AND resource_id=$1", detail.ID).Scan(&n); err != nil || n != 8 {
		t.Fatalf("audit count %d err %v", n, err)
	}
	t.Log("PG authenticated; blank edit kept password; stale update and probe 409; rotation success/failed/success; single-row encrypted storage and owner binding; 8 audit events")
}

func TestD26ConnectionFieldsAndCandidatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	path := connectionPath(h.EnvID)
	in, _ := localConnection(t, h, "报表-A")
	bad := func(v dbconn.DatabaseConnectionInput, field string) {
		t.Helper()
		b := databaseRequest(t, h, "POST", path, v, 422, nil)
		if !bytes.Contains(b, []byte(`"field":"`+field+`"`)) {
			t.Fatalf("missing field %s", field)
		}
	}
	for _, key := range []string{"socketFactory", "  ALLOWloadlocalINFILE ", "allowUrlInLocalInfile", "host", "password", "user", "dbname", "options", "sslrootcert", "sslkey", "service", "%73ocketFactory", ""} {
		v := in
		v.Settings = []dbconn.Setting{{Key: key, Value: "ignored"}}
		bad(v, "settings[0].key")
	}
	for _, key := range []string{"sslmode", "currentSchema", "connect_timeout"} {
		v := in
		v.Settings = []dbconn.Setting{{Key: key, Value: ""}}
		bad(v, "settings[0].value")
	}
	v := in
	v.Settings = []dbconn.Setting{{Key: "sslmode", Value: "require"}, {Key: " SSLmode ", Value: "disable"}}
	bad(v, "settings[1].key")
	v = in
	v.Host = "host/db"
	bad(v, "host")
	v = in
	v.Host = "0.0.0.0"
	bad(v, "host")
	v = in
	v.Port = 65536
	bad(v, "port")
	v = in
	v.Password = ""
	bad(v, "password")
	v = in
	v.Name = ""
	bad(v, "name")
	for _, name := range []string{"报表-A", "报表-B", "报表-C", "业务"} {
		in.Name = name
		databaseRequest(t, h, "POST", path, in, 201, nil)
	}
	var opts environment.CandidateListResponse
	start := "/candidates?q=" + url.QueryEscape("报表") + "&limit=2"
	first := databaseRequest(t, h, "GET", path+start, nil, 200, &opts)
	for _, k := range []string{"host", "username", "port", "dbname", "settings", "Password", "lastTest", "127.0.0.1"} {
		if bytes.Contains(first, []byte(k)) {
			t.Fatal("extra candidate field", k)
		}
	}
	if len(opts.Items) != 2 || opts.NextCursor == "" || opts.Items[0].ID != "报表-A" || opts.Items[0].Name != opts.Items[0].ID {
		t.Fatal("candidates page 1")
	}
	next := start + "&cursor=" + url.QueryEscape(opts.NextCursor)
	databaseRequest(t, h, "GET", connectionPath("main")+next, nil, 400, nil)
	databaseRequest(t, h, "GET", path+next, nil, 200, &opts)
	if len(opts.Items) != 1 || opts.Items[0].ID != "报表-C" || opts.NextCursor != "" {
		t.Fatal("candidates page 2")
	}
	databaseRequest(t, h, "GET", path+"?limit=201", nil, 400, nil)
	databaseRequest(t, h, "GET", path+"/candidates?cursor=bad", nil, 400, nil)
	databaseRequest(t, h, "GET", path+"/candidates?q=%25", nil, 200, &opts)
	if len(opts.Items) != 0 || opts.Items == nil {
		t.Fatal("literal search")
	}
	var list dbconn.DatabaseConnectionList
	raw := databaseRequest(t, h, "GET", path+"?q=-a", nil, 200, &list)
	if len(list.Items) != 1 || list.Items[0].Name != "报表-A" || bytes.Contains(raw, []byte("username")) {
		t.Fatal("management summary")
	}
	h.API("PUT", "/api/v1/system/settings/security", map[string]any{"outboundStrict": true, "outboundAllowlist": []string{}}, 200, nil)
	bad(in, "host")
	var blocked dbconn.DatabaseConnectionTest
	b := databaseRequest(t, h, "POST", path+"/"+list.Items[0].ID+"/test", map[string]int{"revision": 1}, 200, &blocked)
	if blocked.Status != "failed" || bytes.Contains(b, []byte(in.Host)) {
		t.Fatal("live outbound denial")
	}
	t.Log("field validation, G03 name-only 2+1, literal search, environment-bound cursor, live policy blocks both new registrations and saved tests")
}

func TestD26DatabasePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	path := connectionPath(h.EnvID)
	in, _ := localConnection(t, h, "业务库")
	var d dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "POST", path, in, 201, &d)
	var user struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "database-reader", "name": "数据库样例"}, 201, &user)
	member := *h
	level := func(l string) {
		h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+user.Account.ID, map[string]string{"level": l}, 200, nil)
	}
	level("read")
	login := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		r := member.DoRaw("POST", "/api/v1/login", map[string]string{"username": "database-reader", "password": pass}, nil)
		defer r.Body.Close()
		for _, c := range r.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if r.StatusCode != 200 || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	member.AdminCookie, member.CSRFCookie = nil, nil
	databaseRequest(t, &member, "GET", path, nil, 401, nil)
	login(user.TemporaryPassword)
	pass := "Sample9!" + store.UID()[:16]
	member.API("POST", "/api/v1/me/password", map[string]string{"current": user.TemporaryPassword, "new": pass}, 200, nil)
	login(pass)
	databaseRequest(t, &member, "GET", connectionPath("main")+"/candidates", nil, 404, nil)
	for _, l := range []string{"read", "operate"} {
		level(l)
		databaseRequest(t, &member, "GET", path+"/candidates", nil, 200, nil)
		databaseRequest(t, &member, "GET", path, nil, 200, nil)
		databaseRequest(t, &member, "GET", path+"/"+d.ID, nil, 403, nil)
		databaseRequest(t, &member, "POST", path, in, 403, nil)
		databaseRequest(t, &member, "PUT", path+"/"+d.ID, in, 403, nil)
		databaseRequest(t, &member, "POST", path+"/"+d.ID+"/test", map[string]int{"revision": 1}, 403, nil)
	}
	level("manage")
	databaseRequest(t, &member, "GET", path+"/"+d.ID, nil, 200, nil)
	databaseRequest(t, &member, "POST", path+"/"+d.ID+"/test", map[string]int{"revision": 1}, 200, nil)
	t.Log("anonymous 401, nonmember 404, viewer and operator only summaries and candidates, manager gets detail and can test")
}

func TestD26StaleTestCannotOverwriteEditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	path := connectionPath(h.EnvID)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	in := dbconn.DatabaseConnectionInput{Name: "握手样例", DBName: "sample", Password: store.UID(), Config: dbconn.Config{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Username: "sample"}}
	var d dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "POST", path, in, 201, &d)
	single := path + "/" + d.ID
	probe := single + "/test"
	done := make(chan int, 1)
	req, err := http.NewRequestWithContext(t.Context(), "POST", h.HTTP.URL+probe, strings.NewReader(`{"revision":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	req.AddCookie(h.AdminCookie)
	req.AddCookie(h.CSRFCookie)
	go func() {
		r, err := h.HTTP.Client().Do(req)
		if err != nil {
			done <- 0
			return
		}
		defer r.Body.Close()
		done <- r.StatusCode
	}()
	_ = l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	peer, err := l.Accept()
	if err != nil {
		t.Fatal("no client for private pending handshake")
	}
	defer peer.Close()
	databaseRequest(t, h, "POST", probe, map[string]int{"revision": 1}, 409, nil)
	in.DBName = "newdb"
	in.Revision = 1
	in.Password = "   "
	databaseRequest(t, h, "PUT", single, in, 200, nil)
	_ = peer.Close()
	select {
	case status := <-done:
		if status != 409 {
			t.Fatal("stale probe HTTP", status)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("stale probe did not finish")
	}
	var current dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "GET", single, nil, 200, &current)
	if current.LastTest != nil || current.Revision != 2 || current.DBName != "newdb" {
		t.Fatal("stale probe modified new revision")
	}
	t.Log("blocked private TLS handshake, duplicate probe 409, edit 200, late receipt 409, revision 2 untested")
}
