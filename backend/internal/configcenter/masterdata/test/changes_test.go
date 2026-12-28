package masterdata_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/configcenter/masterdata"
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
 + (SELECT count(*) FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'region_id'=$1)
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

func TestHostPlacementTracksCurrentDirectoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID
	create := func(level, name, parent string) string {
		t.Helper()
		var row struct{ ID string }
		h.API("POST", base+"/master-data", map[string]string{"sourceType": level, "sourceName": name, "code": name, "parentId": parent}, 201, &row)
		return row.ID
	}
	first := create("enterprise", "first", "")
	second := create("enterprise", "second", "")
	east := create("region", "east", first)
	west := create("region", "west", second)
	zone := create("security_domain", "east-dmz", east)
	var machine host.HostAssetView
	h.API("POST", base+"/hosts", map[string]string{"hostName": "zone-test", "address": "192.0.2.126", "securityZoneId": zone}, 201, &machine)
	path := base + "/hosts/" + machine.ID
	if machine.EnterpriseID != first || machine.RegionID != east || machine.SecurityZoneID != zone {
		t.Fatalf("zone must select its own region: %+v", machine)
	}
	h.API("PUT", base+"/master-data/"+east, map[string]string{"sourceType": "region", "sourceName": "华东新区", "parentId": second, "code": "new-east"}, 200, nil)
	h.API("PUT", base+"/master-data/"+zone, map[string]string{"sourceType": "security_domain", "sourceName": "华东内网", "parentId": east, "code": "changed"}, 200, nil)
	var latest host.HostAssetView
	h.API("GET", path, nil, 200, &latest)
	if latest.EnterpriseID != second || latest.RegionCode != "new-east" || latest.RegionName != "华东新区" || latest.SecurityZoneName != "华东内网" || latest.Revision != machine.Revision {
		t.Errorf("rename and enterprise change should be visible without rewriting the host: %+v", latest)
	}
	var page masterdata.MasterDataPage
	h.API("GET", base+"/master-data", nil, 200, &page)
	counts := map[string]int{}
	for _, row := range page.Items {
		counts[row.ID] = row.HostCount
	}
	if counts[first] != 0 || counts[second] != 1 || counts[east] != 1 || counts[zone] != 1 || counts[west] != 0 {
		t.Errorf("host counts after moving region: %v", counts)
	}
	move := map[string]string{"sourceType": "security_domain", "sourceName": "迁区内网", "parentId": west}
	h.API("PUT", base+"/master-data/"+zone, move, 409, nil)
	var reassigned host.HostAssetView
	h.API("PUT", path, map[string]any{"revision": latest.Revision, "regionId": west}, 200, &reassigned)
	if reassigned.RegionID != west || reassigned.SecurityZoneID != "" || reassigned.FieldSources["security_zone_id"].Source != "" {
		t.Fatalf("incompatible zone or source left behind: %+v", reassigned)
	}
	var rule struct{ ID string }
	h.API("POST", base+"/region-rules", map[string]any{"name": "边界", "cidrs": []string{"192.0.2.0/24"}, "targetSecurityZone": zone, "targetRegion": east}, 201, &rule)
	h.API("PUT", base+"/master-data/"+zone, move, 409, nil)
	h.API("DELETE", base+"/region-rules/"+rule.ID, nil, 200, nil)
	h.API("PUT", base+"/master-data/"+zone, move, 200, nil)
}
