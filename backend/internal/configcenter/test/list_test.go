package configcenter_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/testkit/sampleproduct"
)

func TestConfigListFiltersAndScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	e, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	appID := e.LegacyAppID()
	path := itemPath(h.EnvID)
	labelPath := "/api/v1/environments/" + h.EnvID + "/config-center/labels"
	var label struct{ ID string }
	itemRequest(t, h, "POST", labelPath, document{"name": "开发环境"}, 201, &label)
	first := itemWrite(t, h, "", document{"key": "BUILD_%1", "value": "ignored-value", "description": "分组说明"}, true)
	second := itemWrite(t, h, "", document{"key": "BUILD_%1", "labelId": label.ID, "value": "other"}, true)
	secret := itemWrite(t, h, "", document{"key": "Secret", "sensitive": true, "secretValue": "must-not-return"}, true)
	itemWrite(t, h, first, document{"key": "BUILD_%1", "value": "ignored-value", "description": "分组说明"}, true)
	seedRawConfigRow(t, e.DB, "config_items", "unlabelled", document{"appId": appID, "key": "buildXY1", "body": "must-not-return"})
	seedRawConfigRow(t, e.DB, "config_items", "wrong-env", document{"appId": appID, "projectId": "elsewhere", "key": "BUILD_%1"})
	seedRawConfigRow(t, e.DB, "config_labels", "wrong-app", document{"appId": "elsewhere", "name": "elsewhere"})
	seedRawConfigRow(t, e.DB, "config_items", "wrong-app", document{"appId": "elsewhere", "key": "BUILD_%1"})
	seedRawConfigRow(t, e.DB, "config_items", "wrong-label", document{"appId": appID, "labelId": "wrong-app", "key": "BUILD_%1"})
	var index struct {
		Items []struct {
			ID    string
			Count int
		}
		Total, DefaultCount, ItemCount int
	}
	itemRequest(t, h, "GET", labelPath, nil, 200, &index)
	if index.Total != 1 || len(index.Items) != 1 || index.Items[0].ID != label.ID || index.Items[0].Count != 1 || index.DefaultCount != 3 || index.ItemCount != 4 {
		t.Errorf("label totals: %+v", index)
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"unlabelled", secret, second, first}},
		{"q=" + url.QueryEscape(" BuILD_%1 "), []string{second, first}},
		{"q=" + url.QueryEscape("说明"), []string{first}},
		{"q=ignored-value", nil},
		{"q=must-not-return", nil},
		{"id=" + first, []string{first}},
		{"id=wrong-env", nil},
		{"labelId=default", []string{"unlabelled", secret, first}},
		{"labelId=" + label.ID + "&q=build", []string{second}},
		{"key=Secret&key=" + url.QueryEscape("BUILD_%1") + "&labelId=default", []string{secret, first}},
		{"key=secret", nil},
		{"labelId=missing", nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			var result struct {
				Items []struct {
					ID, LabelID, Value  string
					Sensitive, HasValue bool
					Revision            int
				}
				Total, Page, PageSize int
			}
			raw, hdr := doCandidateGET(t, h, path+"?"+tc.query, 200, &result)
			if strings.Contains(string(raw), "must-not-return") || strings.Contains(string(raw), "secretEncB64") || hdr.Get("Cache-Control") != "no-store" {
				t.Error("unexpected fields or cache policy")
			}
			var got []string
			for _, row := range result.Items {
				got = append(got, row.ID)
				if row.ID == first && row.Revision != 2 {
					t.Errorf("revision %d", row.Revision)
				}
				if row.ID == secret && (!row.Sensitive || !row.HasValue || row.Value != "") {
					t.Error("sensitive projection")
				}
				if row.ID == "unlabelled" && row.LabelID != "default" {
					t.Errorf("effective label %q", row.LabelID)
				}
			}
			if result.Total != len(tc.want) || result.PageSize != 20 || result.Page != 1 || result.Items == nil || !slices.Equal(got, tc.want) {
				t.Errorf("got ids=%v total=%d page=%d size=%d, want %v", got, result.Total, result.Page, result.PageSize, tc.want)
			}
		})
	}
	for _, q := range []string{"page=0", "pageSize=201", "id=%00", "q=%FF", "labelId=" + strings.Repeat("a", 129), "key=", "key=a" + strings.Repeat("&key=b", 200), "key=" + strings.Repeat("x", 257)} {
		itemRequest(t, h, "GET", path+"?"+q, nil, 400, nil)
	}
}

func TestConfigListOpenAPI(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	for route, model := range map[string]string{"items": "ConfigItemListResponse", "labels": "ConfigLabelListResponse"} {
		op := doc.Paths["/environments/{environment}/config-center/"+route]["get"].(map[string]any)
		ok := op["responses"].(map[string]any)["200"].(map[string]any)
		content := ok["content"].(map[string]any)["application/json"].(map[string]any)
		if got := content["schema"].(map[string]any)["$ref"]; got != "#/components/schemas/"+model {
			t.Errorf("%s schema: %v", route, got)
		}
		if route == "items" {
			params, _ := op["parameters"].([]map[string]any)
			for _, key := range []string{"page", "pageSize", "q", "id", "labelId", "key"} {
				if !slices.ContainsFunc(params, func(p map[string]any) bool { return p["in"] == "query" && p["name"] == key }) {
					t.Errorf("missing %q", key)
				}
			}
		}
	}
}
