package version_test

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const n06System = "/api/v1/system/product-versions"

func n06List(env string) string        { return "/api/v1/environments/" + env + "/product-versions" }
func n06Detail(id string) string       { return n06System + "/" + url.PathEscape(id) }
func n06Scripts(env, id string) string { return n06List(env) + "/" + url.PathEscape(id) + "/scripts" }
func n06Diff(from, to string) string {
	return n06System + "/diff?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
}

// Use production session and token middleware. Never log response bodies or credentials.
type versionClient struct {
	h       *sampleproduct.ClusterHarness
	headers map[string]string
}

func (c versionClient) get(t *testing.T, path string, status int, out any) []byte {
	t.Helper()
	res := c.h.DoRaw("GET", path, nil, c.headers)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal("read response")
	}
	if res.StatusCode != status {
		t.Errorf("GET status %d, want %d", res.StatusCode, status)
		return nil
	}
	if status == 404 {
		var env httpx.ErrorEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Error.Code != httpx.ErrCodeNotFound {
			t.Error("expected generic NOT_FOUND envelope")
		}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		t.Error("invalid response shape")
	}
	return raw
}

func (c versionClient) hidden(t *testing.T, path, missing string) {
	t.Helper()
	if !bytes.Equal(c.get(t, path, 404, nil), c.get(t, missing, 404, nil)) {
		t.Error("response differs from absent version")
	}
}

func (c versionClient) visible(t *testing.T, path string, want ...string) {
	t.Helper()
	var list struct {
		Items []version.ProductVersion
		Total int
	}
	c.get(t, path, 200, &list)
	ids := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) || list.Total != len(want) {
		t.Error("unexpected version list scope")
	}
}

func n06Account(t *testing.T, h *sampleproduct.ClusterHarness, name, env, level string) (versionClient, string) {
	t.Helper()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": name, "name": name}, 201, &account)
	if env != "" {
		h.API("PUT", "/api/v1/system/environments/"+env+"/members/"+account.Account.ID, map[string]string{"level": level}, 200, nil)
	}
	user := *h
	login := func(pass string) {
		t.Helper()
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", map[string]string{"username": name, "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = c
			case httpx.CSRFCookieName:
				user.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("test login failed")
		}
	}
	login(account.TemporaryPassword)
	password := "Viewer!8" + rand.Text()
	user.API("POST", "/api/v1/me/password", map[string]string{"current": account.TemporaryPassword, "new": password}, 200, nil)
	login(password)
	return versionClient{h: &user}, account.Account.ID
}

func TestN06VersionReadersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a, b := h.EnvID, "main"
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal("build local manifest")
	}
	kit := "1.0.0/" + sampleproduct.ProductCode + "/"
	var shared version.ProductVersion
	h.API("POST", n06System+"/import", map[string]string{"manifestRelPath": kit + "manifest-v2.json"}, 201, &shared)
	local := func(env string) string {
		var pv version.ProductVersion
		h.API("POST", n06List(env)+"/import-v1", map[string]string{"manifestRelPath": kit + "package.json", "product": "local-sample"}, 201, &pv)
		if pv.ID == "" || pv.EnvID != env || pv.FormatVersion != 1 || len(pv.Artifacts) == 0 || len(pv.Scripts) != 0 {
			t.Fatal("invalid V1 fixture")
		}
		return pv.ID
	}
	left, right := local(a), local(b)
	if left == right || shared.ID == "" || shared.FormatVersion != 2 {
		t.Fatal("independent import IDs required")
	}
	reader, uid := n06Account(t, h, "n06-viewer", a, "read")
	operator, _ := n06Account(t, h, "n06-operator", b, "operate")
	outsider, _ := n06Account(t, h, "n06-unbound", "", "")
	admin := versionClient{h: h}
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	anon := versionClient{h: &guest}
	const missing = "missing-n06"
	t.Run("anonymous", func(t *testing.T) {
		for _, path := range []string{n06Detail(shared.ID), n06Detail(left), n06Diff(left, right), n06Scripts(a, left), filesURL(a, left)} {
			anon.get(t, path, 401, nil)
		}
	})
	t.Run("shared", func(t *testing.T) {
		for _, client := range []versionClient{admin, reader, operator, outsider} {
			client.visible(t, n06System, shared.ID)
			var pv version.ProductVersion
			client.get(t, n06Detail(shared.ID), 200, &pv)
			if pv.ID != shared.ID || pv.Scope != version.ScopePlatform || len(pv.Services) == 0 {
				t.Error("shared version changed")
			}
			client.get(t, n06Diff(shared.ID, shared.ID), 200, nil)
		}
		outsider.get(t, n06List(a), 404, nil)
		outsider.get(t, n06Scripts(a, shared.ID), 404, nil)
	})
	for _, tc := range []struct {
		name              string
		client            versionClient
		env, own, foreign string
	}{
		{"reader-A", reader, a, left, right}, {"operator-B", operator, b, right, left},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.client
			c.visible(t, n06List(tc.env), tc.own, shared.ID)
			var pv version.ProductVersion
			c.get(t, n06Detail(tc.own), 200, &pv)
			if pv.ID != tc.own || pv.EnvID != tc.env || len(pv.Artifacts) == 0 {
				t.Error("local detail lost")
			}
			var view version.VersionScriptsView
			c.get(t, n06Scripts(tc.env, tc.own), 200, &view)
			if view.VersionID != tc.own || view.Items == nil || len(view.Items) != 0 {
				t.Error("visible empty script list lost")
			}
			c.get(t, n06Scripts(tc.env, shared.ID), 200, nil)
			c.get(t, filesURL(tc.env, tc.own), 200, nil)
			c.hidden(t, filesURL(tc.env, tc.foreign), filesURL(tc.env, missing))
			c.hidden(t, n06Detail(tc.foreign), n06Detail(missing))
			c.hidden(t, n06Scripts(tc.env, tc.foreign), n06Scripts(tc.env, missing))
			for _, other := range []string{tc.own, shared.ID} {
				c.hidden(t, n06Diff(tc.foreign, other), n06Diff(missing, other))
				c.hidden(t, n06Diff(other, tc.foreign), n06Diff(other, missing))
				var diff version.VersionDiff
				c.get(t, n06Diff(other, tc.own), 200, &diff)
				if diff.FromVersionID != other || diff.ToVersionID != tc.own {
					t.Error("visible diff changed")
				}
			}
			c.hidden(t, n06Diff(tc.foreign, tc.foreign), n06Diff(missing, missing))
		})
	}
	t.Run("unbound", func(t *testing.T) {
		outsider.hidden(t, n06Detail(right), n06Detail(missing))
		outsider.hidden(t, n06Diff(left, shared.ID), n06Diff(missing, shared.ID))
		outsider.hidden(t, n06Diff(shared.ID, right), n06Diff(shared.ID, missing))
	})
	t.Run("uncached", func(t *testing.T) {
		for _, path := range []string{n06System, n06List(a), n06Detail(left), n06Diff(left, shared.ID), n06Scripts(a, left), filesURL(a, left)} {
			res := reader.h.DoRaw("GET", path, nil, nil)
			res.Body.Close()
			if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
				t.Error("version response requires no-store")
			}
		}
	})
	t.Run("pathAndAlias", func(t *testing.T) {
		admin.hidden(t, n06Scripts(a, right), n06Scripts(a, missing))
		admin.hidden(t, n06Scripts(b, left), n06Scripts(b, missing))
		admin.get(t, n06Detail(right), 200, nil)
		admin.get(t, n06Diff(left, right), 200, nil)
		spoof := versionClient{h: reader.h, headers: map[string]string{httpx.CanonicalEnvHeader: b}}
		spoof.hidden(t, n06Detail(right)+"?project="+a, n06Detail(missing)+"?project="+a)
		reader.hidden(t, httpx.LegacyPrefix+n06Detail(right), httpx.LegacyPrefix+n06Detail(missing))
		reader.hidden(t, httpx.LegacyPrefix+n06Diff(left, right), httpx.LegacyPrefix+n06Diff(left, missing))
		reader.hidden(t, httpx.LegacyPrefix+n06Scripts(a, right), httpx.LegacyPrefix+n06Scripts(a, missing))
	})
	t.Run("dualMembershipAndRevocation", func(t *testing.T) {
		var pat struct {
			Token string
			Item  struct{ ID string }
		}
		res := reader.h.DoRaw("POST", "/api/v1/me/tokens", map[string]any{"name": "n06-personal", "expiresInDays": 1}, nil)
		defer res.Body.Close()
		if res.StatusCode != 201 || json.NewDecoder(res.Body).Decode(&pat) != nil || pat.Token == "" || pat.Item.ID == "" {
			t.Fatal("token creation failed")
		}
		bearer := versionClient{h: &guest, headers: map[string]string{"Authorization": "Bearer " + pat.Token}}
		membership := "/api/v1/system/environments/" + b + "/members/" + uid
		bearer.hidden(t, n06Detail(right), n06Detail(missing))
		h.API("PUT", membership, map[string]string{"level": "manage"}, 200, nil)
		for _, client := range []versionClient{reader, bearer} {
			client.get(t, n06Detail(right), 200, nil)
			client.get(t, n06Diff(left, right), 200, nil)
			client.get(t, n06Scripts(b, right), 200, nil)
			client.hidden(t, n06Scripts(a, right), n06Scripts(a, missing))
		}
		h.API("DELETE", membership, nil, 200, nil)
		for _, client := range []versionClient{reader, bearer} {
			client.hidden(t, n06Detail(right), n06Detail(missing))
			client.hidden(t, n06Diff(left, right), n06Diff(left, missing))
			client.hidden(t, n06Diff(right, left), n06Diff(missing, left))
			client.get(t, n06Scripts(b, right), 404, nil)
			client.hidden(t, n06Scripts(a, right), n06Scripts(a, missing))
			client.get(t, n06Detail(left), 200, nil)
			client.get(t, n06Detail(shared.ID), 200, nil)
			client.get(t, filesURL(b, right), 404, nil)
		}
		reader.h.API("DELETE", "/api/v1/me/tokens/"+pat.Item.ID, nil, 200, nil)
		bearer.get(t, n06Detail(shared.ID), 401, nil)
		bearer.get(t, n06Detail(left), 401, nil)
	})
}

// The V1 importer creates no script rows. Inject synthetic children separately
// to cover old or externally populated data and preview of previous versions.
func TestN06VersionScriptScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	admin := versionClient{h: h}
	a, b := h.EnvID, "main"
	execFilesFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_path,content,sha256)
 SELECT 'n06-'||id,id,'check','bin/test','sample-'||id,repeat('a',64)
 FROM delivery_product_versions WHERE id IN ('other','busy','platform');
 UPDATE delivery_product_versions SET upgrade_from='["v3"]' WHERE id='platform';
 INSERT INTO delivery_product_versions(id,product,version,scope,env_id,format_version,status,manifest_sha256)
 VALUES ('orphan','sample','orphan','env_local','missing-env',1,'ready','sample'),
 ('no-owner','sample','empty','env_local','',1,'ready','sample'),
 ('bad-shared','sample','bad1','platform','',1,'ready','sample'),
 ('bound-shared','sample','bad2','platform','main',2,'ready','sample'),
 ('bad-local','sample','bad3','env_local','main',2,'ready','sample'),
 ('pending-local','sample','waiting','env_local','main',1,'importing','sample')`)
	t.Run("wrongEnvironment", func(t *testing.T) {
		admin.hidden(t, n06Scripts(a, "other"), n06Scripts(a, "absent"))
		svc := h.Server.ProductVersionService()
		for _, pair := range [][2]string{{a, "other"}, {b, "local"}, {a, "busy"}, {b, "pending-local"}, {"", "no-owner"}, {"", "platform"}} {
			if _, err := svc.GetVersionScriptsForEnv(t.Context(), pair[0], pair[1]); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("script service case %s did not return absent", pair[1])
			}
		}
	})
	t.Run("owner", func(t *testing.T) {
		var view version.VersionScriptsView
		admin.get(t, n06Scripts(b, "other"), 200, &view)
		if view.VersionID != "other" || len(view.Items) != 1 || view.Items[0].ContentPreview != "sample-other" {
			t.Fatal("local preview lost")
		}
	})
	t.Run("notReadyOrOrphan", func(t *testing.T) {
		admin.visible(t, n06System, "platform", "empty")
		admin.visible(t, n06List(b), "platform", "empty", "other")
		for _, id := range []string{"busy", "orphan", "no-owner", "pending-local", "bad-shared", "bound-shared", "bad-local"} {
			admin.hidden(t, n06Detail(id), n06Detail("absent"))
			admin.hidden(t, n06Diff(id, "platform"), n06Diff("absent", "platform"))
			admin.hidden(t, n06Diff("platform", id), n06Diff("platform", "absent"))
			admin.hidden(t, n06Scripts(b, id), n06Scripts(b, "absent"))
			admin.hidden(t, filesURL(b, id), filesURL(b, "absent"))
		}
	})
	t.Run("previousOnlyReadyPlatform", func(t *testing.T) {
		check := func(want string) {
			t.Helper()
			var view version.VersionScriptsView
			admin.get(t, n06Scripts(a, "platform"), 200, &view)
			if len(view.Items) != 1 || view.Items[0].ContentPreview != "sample-platform" {
				t.Fatal("current preview lost")
			}
			sc := view.Items[0]
			if sc.PrevContentSample != want || (sc.PreviousSHA256 != "") != (want != "") {
				t.Error("previous script did not respect visibility")
			}
		}
		check("")
		execFilesFixture(t, h.DB, `UPDATE delivery_product_versions SET status='ready' WHERE id='busy'`)
		check("sample-busy")
		execFilesFixture(t, h.DB, `UPDATE delivery_product_versions SET upgrade_from='["v1"]' WHERE id='platform'`)
		check("")
	})
	t.Run("invalidIDs", func(t *testing.T) {
		admin.hidden(t, n06Detail("\x00"), n06Detail("absent"))
		admin.hidden(t, n06Diff("platform", "\x00"), n06Diff("platform", "absent"))
		admin.hidden(t, n06Scripts(b, "\x00"), n06Scripts(b, "absent"))
		admin.get(t, n06System+"/diff?from=platform", 400, nil)
	})
}

// No version child tables exist. An inaccessible second endpoint must be
// rejected even when the first endpoint would fail while loading its body.
func TestN06BeforeVersionExpansionPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	db.SetMaxOpenConns(1)
	execFilesFixture(t, db, `CREATE TABLE delivery_product_versions
 (id text, scope text, env_id text, format_version integer, status text);
 CREATE TABLE iam_users(id text, account_status text, is_admin boolean);
 INSERT INTO iam_users VALUES ('reader','active',false);
 CREATE TABLE iam_memberships(project_id text,user_id text,level text);
 CREATE TABLE env_environments(id text);
 INSERT INTO env_environments VALUES ('a'),('b');
 INSERT INTO iam_memberships VALUES ('a','reader','read');
 INSERT INTO delivery_product_versions VALUES
 ('left','env_local','a',1,'ready'),('right','env_local','b',1,'ready');
 SET default_transaction_read_only = on`)
	mux := http.NewServeMux()
	version.NewService(version.Options{DB: db, ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) { return httpx.Actor{ID: "reader"}, true }}).RegisterRoutes(mux)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{n06Detail("right"), 404}, {n06Diff("left", "right"), 404}, {n06Diff("right", "left"), 404},
		{n06Detail("left"), 500}, {n06Diff("left", "left"), 500},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status || bytes.Contains(w.Body.Bytes(), []byte("delivery_version")) || bytes.Contains(w.Body.Bytes(), []byte("pq:")) {
			t.Errorf("response status %d, expected sanitized %d", w.Code, tc.status)
		}
	}
}
