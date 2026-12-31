package node_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/testkit"
)

// 目标主机按编号、名称、地址都认；停用、退役、别的环境和不存在的一次报全。
func TestRequireHostsInEnvironmentPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "env-a")
	testkit.AddEnvironment(t, db, "env-b")
	if _, err := db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at,retired_at) VALUES
 ('n-a','env-a','one','10.0.0.99','hash-a',NULL,NULL),
 ('n-b','env-a','two','10.0.0.99','hash-b',NULL,NULL),
 ('n-ok','env-a','host-ok','10.0.0.1','1',NULL,NULL),('n-dis','env-a','host-disabled','10.0.0.2','2',now(),NULL),('n-ret','env-a','host-retired','10.0.0.3','3',NULL,now()),
 ('n-other','env-b','host-foreign','10.0.0.9','4',NULL,NULL),('n-1-old','env-a','reinstalled-old','10.0.0.30','5',NULL,now()),('n-2-new','env-a','reinstalled','10.0.0.30','6',NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,retired_at,deleted_at) VALUES('env-a','a1','asset','10.0.0.20','active',NULL,NULL),
 ('env-a','a2','asset-retired','10.0.0.21','retired',now(),NULL),('env-a','a3','replaced','10.0.0.22','retired',now(),NULL),('env-a','a4','replaced','10.0.0.22','active',NULL,NULL),('env-a','a6','a3','10.0.0.25','active',NULL,NULL),('env-a','a5','asset-deleted','10.0.0.23','active',NULL,now())`); err != nil {
		t.Fatal(err)
	}
	if err := node.RequireHostsInEnvironment(t.Context(), db, "env-a", []string{"n-ok", "host-ok", "10.0.0.1", "asset", "replaced", "10.0.0.22", "10.0.0.30", "one", "n-b", ""}); err != nil {
		t.Fatalf("在用的主机被拒绝：%v", err)
	}
	if err := node.RequireHostsInEnvironment(t.Context(), db, "env-a", nil); err != nil {
		t.Fatal(err)
	}
	err := node.RequireHostsInEnvironment(t.Context(), db, "env-a", []string{"host-ok", "a3", "host-disabled", "host-retired", "host-foreign", "ghost", "asset-retired", "asset-deleted", " 10.0.0.99 ", "10.0.0.99"})
	var refused *httpx.ReleaseError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity {
		t.Fatalf("应当拒绝，得到 %v", err)
	}
	for _, want := range []string{"host-disabled（已停用）", "host-retired（已退服）", "host-foreign（不存在或不属于当前环境）", "ghost（不存在", "asset-retired（已退服）", "a3（已退服）", "asset-deleted（不存在"} {
		if !strings.Contains(refused.Message, want) {
			t.Errorf("没有说明 %s：%s", want, refused.Message)
		}
	}
	if strings.Count(refused.Message, "10.0.0.99（匹配到多个在用节点") != 1 {
		t.Errorf("相同地址应只提示一次歧义：%s", refused.Message)
	}
	if strings.Contains(refused.Message, "host-ok") {
		t.Errorf("把正常的主机也列了进去：%s", refused.Message)
	}
}
