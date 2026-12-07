package legacycmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHostAndSourceRead(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	goSide := side{url: srv.URL}
	sides := []side{goSide}
	oracle := os.Getenv("LIVEOPS_CMDB_ORACLE_URL")
	if oracle != "" {
		sides = append(sides, side{url: oracle})
	}

	seed := map[string][]doc{
		hostKind: {
			{"id": "host-a", "appid": "cm-app", "host_name": "alpha.prod", "host_innerip": "192.0.2.1", "status": "true", "os_info": "linux", "group_id": "area-a", "last_updated_date": "2025-01-02 10:00:00", "service_group": []doc{{"group_id": "module-a", "appid": "cm-app"}}},
			{"id": "host-b", "appid": "cm-app", "host_name": "beta-host", "host_innerip": "192.0.2.2", "status": "false", "os_info": "windows", "group_id": "area-b", "last_updated_date": "2025-01-03 10:00:00", "service_group": []doc{{"group_id": "module-b", "appid": "cm-app"}}},
			{"id": "host-c", "appid": "cm-app", "host_name": "alpha2", "host_innerip": "198.51.100.1", "os_info": "linux"},
		},
		"cmdb_m_tenant_t": {
			{"id": "tenant-storage", "inst_id": "tenant-root", "appid": "cmdb_system", "obj_name": "Enterprise"},
			{"id": "tenant-empty", "inst_id": "tenant-empty", "appid": "cm-app", "obj_name": "Empty enterprise"},
		},
		"cmdb_m_region_t": {
			{"id": "region-storage-a", "inst_id": "region-a", "appid": "cmdb_system", "belong": "tenant-root", "obj_name": "Region A"},
			{"id": "region-storage-b", "inst_id": "region-b", "appid": "cmdb_system", "belong": "tenant-root", "obj_name": "Region B"},
		},
		"cmdb_m_security_area_t": {
			{"id": "area-storage-a", "inst_id": "area-a", "appid": "cmdb_system", "belong": "region-a", "obj_name": "Area A"},
			{"id": "area-storage-b", "inst_id": "area-b", "appid": "cmdb_system", "belong": "region-b", "obj_name": "Area B"},
		},
		"cmdb_m_set_t":    {{"id": "set-storage", "inst_id": "set-a", "appid": "cm-app", "belong": "biz-a"}},
		"cmdb_m_module_t": {{"id": "module-storage", "inst_id": "module-a", "appid": "cm-app", "belong": "set-a"}},
		systemUser: {
			{"id": "os-user", "appid": "cm-app", "system_user_oid": "os-id", "name": "fixture-user"},
			{"id": "os-user-empty", "appid": "cm-app", "system_user_oid": "os-id-empty", "name": "fixture-empty"},
		},
		systemUserHost: {{"id": "os-link", "appid": "cm-app", "system_user_oid": "os-id", "host_name": "alpha.prod"}},
	}
	column := doc{"id": "os-map", "appid": "cmdb_system", "uniqueId": "m_host", "propertyId": "os_info", "order": 15, "source": "01", "mappingTable": doc{"linux": "Linux"}}

	pgRows := func(fixture map[string][]doc) {
		t.Helper()
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for family, rows := range fixture {
			for _, row := range rows {
				if err := persist(context.Background(), tx, family, row, true); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	pgRows(seed)
	pgRows(map[string][]doc{columns: {column}})
	if oracle != "" {
		seed["cmdb_model_columns_t"] = []doc{{"id": "os-map", "appid": "cmdb_system", "unique_id": "m_host", "property_id": "os_info", "order": 15, "source": "01", "mapping_table": doc{"linux": "Linux"}}}
		body, err := json.Marshal(seed)
		if err != nil {
			t.Fatal(err)
		}
		client := http.Client{Timeout: 12 * time.Second}
		fixture := func(action string) {
			resp, err := client.Post(oracle+"/liveops/cmdb/__oracle/"+action, "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("original fixture returned %d", resp.StatusCode)
			}
		}
		t.Cleanup(func() { fixture("unseed") })
		fixture("seed")
	}

	for _, tc := range []struct {
		name      string
		filters   doc
		ids       []string
		pageTotal int
		msg       string
	}{
		{"default page", doc{"pageSize": 1}, []string{"host-b"}, 3, ""},
		{"second page", doc{"pageNumber": 2, "pageSize": 1}, []string{"host-a"}, 3, ""},
		{"third page", doc{"pageNumber": 3, "pageSize": 1}, []string{"host-c"}, 3, ""},
		{"empty page", doc{"pageNumber": 9, "pageSize": 1}, []string{}, 3, ""},
		{"invalid integer defaults", doc{"pageNumber": 0, "pageSize": -1}, []string{"host-b", "host-a", "host-c"}, 3, ""},
		{"sort", doc{"sort": doc{"field": "host_name", "order": "ascend"}}, []string{"host-a", "host-c", "host-b"}, 3, ""},
		{"comma terms", doc{"keyword": "198.51.100.1,beta-host"}, []string{"host-b", "host-c"}, 2, ""},
		{"keyword analyzed token", doc{"keyword": "host"}, []string{"host-b"}, 1, ""},
		{"keyword analyzed case", doc{"keyword": "HOST"}, []string{}, 0, ""},
		{"keyword analyzed full term", doc{"keyword": "alpha"}, []string{}, 0, ""},
		{"keyword substring type 2", doc{"type": "2", "keyword": "alpha"}, []string{"host-a", "host-c"}, 2, ""},
		{"keyword literal dot", doc{"type": "2", "keyword": "alpha.prod"}, []string{"host-a"}, 1, ""},
		{"field equals before mapping", doc{"conditions": []doc{{"column": "os_info", "operation": "is", "value": "linux"}}}, []string{"host-a", "host-c"}, 2, ""},
		{"field substring", doc{"conditions": []doc{{"column": "host_name", "operation": "regex", "value": "alpha*"}}}, []string{"host-a", "host-c"}, 2, ""},
		{"status false includes missing", doc{"conditions": []doc{{"column": "status", "operation": "is", "value": "false"}}}, []string{"host-b", "host-c"}, 2, ""},
		{"status not false is true", doc{"conditions": []doc{{"column": "status", "operation": "ne", "value": "false"}}}, []string{"host-a"}, 1, ""},
		{"tenant group", doc{"instId": "tenant-root", "modelType": "m_tenant"}, []string{"host-b", "host-a"}, 2, ""},
		{"region group", doc{"instId": "region-a", "modelType": "m_region"}, []string{"host-a"}, 1, ""},
		{"nested group existence", doc{"instId": "missing", "modelType": "m_biz", "groupType": "2"}, []string{"host-b", "host-a"}, 2, ""},
		{"area group existence", doc{"instId": "missing", "modelType": "m_region", "groupType": "3"}, []string{"host-b", "host-a"}, 2, ""},
		{"monitor without metrics", doc{"type": "3", "keyword": "192.0.2"}, []string{"host-a", "host-b"}, 2, ""},
		{"system user host", doc{"type": "1", "userName": "fixture-user", "pageNumber": 3, "pageSize": 1}, []string{"host-a"}, 0, ""},
		{"system user enterprise group", doc{"type": "1", "userName": "fixture-user", "area": doc{"enterpriseId": "tenant-root"}}, []string{"host-a"}, 0, ""},
		{"system user service group", doc{"type": "1", "userName": "fixture-user", "service": doc{"enterpriseId": "biz-a"}}, []string{"host-a"}, 0, ""},
		{"system user host fallthrough", doc{"type": "1", "userName": "fixture-user", "keyword": "beta"}, []string{}, 0, ""},
		{"system user not found", doc{"type": "1", "userName": "unknown"}, nil, 0, "find system user error, user not exist"},
		{"system user has no links", doc{"type": "1", "userName": "fixture-empty"}, nil, 0, "find system user error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := doc{"pageNumber": 1, "pageSize": 10}
			for key, value := range tc.filters {
				input[key] = value
			}
			got := goSide.req(t, "POST", "/host/list", input)
			if tc.msg != "" {
				if got["status"] != float64(-1) || got["msg"] != tc.msg || got["pageInfo"] != nil || got["data"] != nil {
					t.Fatalf("host error %v", got)
				}
			} else {
				list, ok := got["data"].([]any)
				if !ok || got["status"] != float64(200) || got["total"] != float64(len(tc.ids)) ||
					got["pageInfo"].(map[string]any)["totalSize"] != float64(tc.pageTotal) || len(list) != len(tc.ids) {
					t.Fatalf("host response %v", got)
				}
				for i, id := range tc.ids {
					row := list[i].(map[string]any)
					if row["id"] != id || row["state_metrics"] != nil || row["disk_metrics"] != nil {
						t.Fatalf("host order and metrics %v", got)
					}
					if (id == "host-a" || id == "host-c") && (row["os_info"] == "Linux") == (input["type"] == "1") {
						t.Fatalf("host field mapping %v", got)
					}
				}
			}
			for _, original := range sides[1:] {
				want := original.req(t, "POST", "/host/list", input)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Go %v\nJava %v", got, want)
				}
			}
		})
	}

	tree := goSide.req(t, "GET", "/sourcemanager", nil)
	if tree["total"] != float64(2) || tree["pageInfo"] != nil {
		t.Fatalf("source tree %v", tree)
	}
	roots := tree["data"].([]any)
	branch := roots[0].(map[string]any)["child"].([]any)[0].(map[string]any)
	if branch["inst_id"] != "region-a" || branch["child"].([]any)[0].(map[string]any)["inst_id"] != "area-a" ||
		len(roots[1].(map[string]any)["child"].([]any)) != 0 {
		t.Fatalf("source tree parent and children %v", tree)
	}
	for _, original := range sides[1:] {
		want := original.req(t, "GET", "/sourcemanager", nil)
		if !reflect.DeepEqual(tree, want) {
			t.Fatalf("Go %v\nJava %v", tree, want)
		}
	}
	t.Run("HTTP pagination binding", func(t *testing.T) {
		client := http.Client{Timeout: 12 * time.Second}
		for _, tc := range []struct {
			body string
			want int
		}{
			{`[]`, 400},
			{`{"pageSize":1}`, 500},
			{`{"pageNumber":1,"pageSize":"10"}`, 500},
		} {
			for _, impl := range sides {
				req, err := http.NewRequest(http.MethodPost, impl.url+HostListPath, strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("ops-appid", "cm-app")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != tc.want {
					t.Fatalf("%s returned %d for %s, want %d", impl.url, resp.StatusCode, tc.body, tc.want)
				}
			}
		}
	})

	t.Run("scoped source records and host type 4", func(t *testing.T) {
		pgRows(map[string][]doc{
			hostKind:                 {{"id": "foreign-host", "appid": "cm-other", "host_name": "foreign"}},
			"cmdb_m_tenant_t":        {{"id": "foreign-tenant", "appid": "cm-other", "inst_id": "foreign-tenant"}},
			"cmdb_m_region_t":        {{"id": "foreign-region", "appid": "cm-other", "inst_id": "foreign-region", "belong": "tenant-root"}},
			"cmdb_m_security_area_t": {{"id": "foreign-area", "appid": "cm-other", "inst_id": "foreign-area", "belong": "region-a"}},
		})
		got := goSide.req(t, "POST", "/host/list", doc{"appid": "cm-other", "pageNumber": 1, "pageSize": 10, "type": "4"})
		if got["total"] != float64(3) || !reflect.DeepEqual(tree, goSide.req(t, "GET", "/sourcemanager", nil)) {
			t.Fatalf("scope escaped %v", got)
		}
	})
	t.Run("nested business group", func(t *testing.T) {
		got := goSide.req(t, "POST", "/host/list", doc{"pageNumber": 1, "pageSize": 10, "groupType": "1", "instId": "biz-a", "modelType": "m_biz"})
		if got["total"] != float64(1) || got["data"].([]any)[0].(map[string]any)["id"] != "host-a" {
			t.Fatalf("nested group %v", got)
		}
	})
	t.Run("source hierarchy reflects main data ingestion", func(t *testing.T) {
		input := doc{
			"enterprise": doc{"appId": "cm-app", "sourceName": "Imported enterprise", "data": "new-tenant"},
			"region":     []doc{{"appId": "cm-app", "sourceName": "Imported region", "data": "new-region"}},
			"security":   []doc{{"appId": "cm-app", "sourceName": "Imported area", "data": "new-area", "belong": "new-region#new-area"}},
		}
		added := goSide.req(t, "POST", "/modelinstance/receiveMainData", input)
		if added["status"] != float64(200) {
			t.Fatalf("main data import %v", added)
		}
		read := goSide.req(t, "GET", "/sourcemanager", nil)
		if read["total"] != float64(3) {
			t.Fatalf("source tree after import %v", read)
		}
		root := read["data"].([]any)[2].(map[string]any)
		region := root["child"].([]any)[0].(map[string]any)
		area := region["child"].([]any)[0].(map[string]any)
		if root["account_id"] != "new-tenant" || region["belong"] != root["inst_id"] || area["belong"] != region["inst_id"] {
			t.Fatalf("imported source parent and child IDs %v", root)
		}
	})
	t.Logf("host and source reads compared across %d implementations", len(sides))
}
