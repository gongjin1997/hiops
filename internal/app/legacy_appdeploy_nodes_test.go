package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestLegacyAppDeployManagedTargetsPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	_, err := db.Exec(`
CREATE TABLE node_agents(id text PRIMARY KEY, project_id text, name text, token_hash text, disabled_at timestamptz, retired_at timestamptz);
CREATE TABLE iam_users(id text PRIMARY KEY, is_admin boolean NOT NULL DEFAULT false, account_status text NOT NULL DEFAULT 'active');
CREATE TABLE iam_memberships(project_id text, user_id text, role text, PRIMARY KEY(project_id,user_id));
INSERT INTO iam_users VALUES ('admin',false,'active'), ('operator',false,'active'), ('foreign',false,'active'), ('padmin',true,'active');
INSERT INTO node_agents VALUES ('a','current','node-a','enrolled',NULL),
 ('disabled','current','node-disabled','enrolled',now()),
 ('unenrolled','current','node-unenrolled','',NULL),
 ('foreign','other','node-foreign','enrolled',NULL);
INSERT INTO node_agents VALUES ('retired','current','node-retired','enrolled',NULL,now());
INSERT INTO iam_memberships VALUES ('current','admin','admin'), ('current','operator','operator'), ('other','foreign','admin');
`)
	if err != nil {
		t.Fatal(err)
	}
	root := &Server{DB: db}
	s := &Server{legacyRoot: root}
	check := func(project, user, role string, hosts ...string) bool {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("project", project)
		req.Header.Set("userid", user)
		req.Header.Set("X-HiOPS-Role", role)
		ok, err := s.checkLegacyAppDeployTargets(req, hosts)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !check("current", "admin", "admin", "node-a") ||
		!check("current", "padmin", "admin", "node-a") ||
		check("current", "admin", "admin", "node-a", "node-foreign") ||
		check("current", "admin", "admin", "node-disabled") ||
		check("current", "admin", "admin", "node-retired") ||
		check("current", "admin", "admin", "node-unenrolled") ||
		check("current", "operator", "admin", "node-a") ||
		check("current", "foreign", "admin", "node-a") ||
		check("current", "admin", "operator", "node-a") {
		t.Fatal("target check did not enforce enrolled nodes and current membership")
	}
	if _, err := db.Exec("INSERT INTO node_agents VALUES ('duplicate','current','node-a','enrolled',NULL)"); err != nil {
		t.Fatal(err)
	}
	if check("current", "admin", "admin", "node-a") {
		t.Fatal("ambiguous hostname was accepted for node-side execution")
	}
}
