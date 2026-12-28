package masterdata_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestMasterDataReferencesAndDeletionPG16(t *testing.T) {
	for _, ref := range []string{"child", "host", "rule"} {
		for _, removeFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/deleteFirst=%t", ref, removeFirst), func(t *testing.T) {
				h := sampleproduct.NewClusterHarness(t, 0)
				base := "/api/v1/environments/" + h.EnvID
				var node struct{ ID string }
				h.API("POST", base+"/master-data", map[string]string{"sourceType": "region", "sourceName": "测试区"}, 201, &node)
				db := h.EnvDB()
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				gate, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback()
				if err := catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
					t.Fatal(err)
				}
				queue := func(remove bool) <-chan int {
					if remove {
						return assettest.QueueWrite(t, ctx, h, "DELETE", base+"/master-data/"+node.ID, "")
					}
					path, body := "/master-data", `{"sourceType":"security_domain","sourceName":"内网","parentId":"%s"}`
					switch ref {
					case "rule":
						path, body = "/region-rules", `{"name":"规则","cidrs":["192.0.2.0/24"],"targetRegion":"%s"}`
					case "host":
						path, body = "/hosts", `{"hostName":"race","address":"192.0.2.33","regionId":"%s"}`
					}
					return assettest.QueueWrite(t, ctx, h, "POST", base+path, fmt.Sprintf(body, node.ID))
				}
				one := queue(removeFirst)
				assettest.WaitCatalogQueue(t, ctx, gate, one, 1)
				two := queue(!removeFirst)
				assettest.WaitCatalogQueue(t, ctx, gate, two, 2)
				if err := gate.Commit(); err != nil {
					t.Fatal(err)
				}
				a, b := <-one, <-two
				var nodes, refs int
				if err := db.QueryRow(`SELECT count(*) FILTER (WHERE id=$1),count(*) FILTER (WHERE parent_id=$1)
 + (SELECT count(*) FROM cmdb_region_rules WHERE target_region=$1)
 + (SELECT count(*) FROM cmdb_instances WHERE kind='cmdb_host_t' AND (payload->>'region_id'=$1 OR payload->>'region_code'=$1))
 FROM config_master_data`, node.ID).Scan(&nodes, &refs); err != nil {
					t.Fatal(err)
				}
				if removeFirst && (a != 200 || b != 422 || nodes != 0 || refs != 0) || !removeFirst && (a != 201 || b != 409 || nodes != 1 || refs != 1) {
					t.Fatalf("HTTP %d/%d nodes=%d refs=%d", a, b, nodes, refs)
				}
			})
		}
	}
}
