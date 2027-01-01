package configcenter_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

// center 是一个环境的配置中心，带着发请求的身份。
type center struct {
	*testing.T
	h    *sampleproduct.ClusterHarness
	base string
}

func newCenter(t *testing.T) center {
	h := sampleproduct.NewClusterHarness(t, 0)
	return center{t, h, "/api/v1/environments/" + h.EnvID + "/config-center"}
}

func (c center) as(level string) center {
	c.Helper()
	c.h = assettest.Member(c.T, c.h, "cfg-"+level, level)
	return c
}

func (c center) label(name string) (out configcenter.ConfigLabel) {
	c.Helper()
	c.h.API(http.MethodPost, c.base+"/labels", map[string]any{"name": name}, http.StatusCreated, &out)
	return out
}

func (c center) create(in map[string]any) (out configcenter.ConfigItem) {
	c.Helper()
	c.h.API(http.MethodPost, c.base+"/items", in, http.StatusCreated, &out)
	return out
}

func (c center) list(query string) (out configcenter.ConfigItemPage) {
	c.Helper()
	c.h.API(http.MethodGet, c.base+"/items?"+query, nil, http.StatusOK, &out)
	return out
}

func (c center) refused(method, path string, body any, fields ...string) {
	c.Helper()
	status, raw := assettest.JSON(c.T, c.h, method, c.base+path, body)
	assettest.RequireFields(c.T, status, raw, nil, fields...)
}

// status 只看状态码，返回响应正文。
func (c center) status(method, path string, body any, want int) string {
	c.Helper()
	got, raw := assettest.JSON(c.T, c.h, method, c.base+path, body)
	if got != want {
		c.Fatalf("%s %s: HTTP %d，应为 %d：%s", method, path, got, want, raw)
	}
	return string(raw)
}

func (c center) audits(action string) (n int) {
	c.Helper()
	if err := c.h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$2`, c.h.EnvID, action).Scan(&n); err != nil {
		c.Fatal(err)
	}
	return n
}

func TestItemsPagePastTwoHundredPostgres(t *testing.T) {
	c := newCenter(t)
	for _, q := range []string{"scope=environment&scope=label", "sensitive=true&sensitive=false", "q=%zz", "limit=9", "filter[labelId]=default"} {
		c.status(http.MethodGet, "/items?"+q, nil, http.StatusBadRequest)
	}
	label := c.label("支付")
	if _, err := c.h.DB.Exec(`INSERT INTO config_items(environment_id,id,label_id,key,value) SELECT $1, 'n'||g,CASE WHEN g%2=0 THEN $2 END,'KEY_'||lpad(g::text,4,'0'),'v'||g FROM generate_series(1,450) g`, c.h.EnvID, label.ID); err != nil {
		t.Fatal(err)
	}
	c.create(map[string]any{"key": "TOKEN", "value": "s3cret-value", "sensitive": true, "description": "支付网关口令"})
	seen := map[string]bool{}
	for page := 1; page <= 3; page++ {
		got := c.list(fmt.Sprintf("page=%d&pageSize=200", page))
		if got.Total != 451 {
			t.Fatalf("总数 %d", got.Total)
		}
		for _, item := range got.Items {
			seen[item.ID] = true
		}
	}
	if len(seen) != 451 {
		t.Fatalf("翻完三页只看到 %d 个", len(seen))
	}
	for query, want := range map[string]int{
		"labelId=" + label.ID: 225, "scope=environment": 226, "sensitive=true": 1, "sensitive=false": 450,
		"q=key_0450": 1, "q=" + "v450": 1, "q=%E6%94%AF%E4%BB%98%E7%BD%91%E5%85%B3": 1, "q=s3cret": 0, "q=%25": 0,
		"labelId=" + label.ID + "&q=KEY_000": 4,
	} {
		if got := c.list(query); got.Total != want {
			t.Errorf("%s：%d 个，应为 %d", query, got.Total, want)
		}
	}
	var labels configcenter.ConfigLabelList
	c.h.API(http.MethodGet, c.base+"/labels", nil, http.StatusOK, &labels)
	if len(labels.Items) != 1 || labels.Items[0].ItemCount != 225 || labels.EnvironmentCount != 226 {
		t.Fatalf("标签计数不对：%+v", labels)
	}
	c.refused(http.MethodGet, "/items?sensitive=maybe", nil, "sensitive")
}

func TestItemEditsKeepSecretsAndHistoryPostgres(t *testing.T) {
	c := newCenter(t)
	const canary = "plain-canary-2026"
	item := c.create(map[string]any{"key": " DB_PASS ", "value": canary, "description": "数据库"})
	if item.Key != "DB_PASS" || item.Value != canary || item.Revision != 1 || item.LabelName != "环境参数" || item.UpdatedBy == "" {
		t.Fatalf("新建结果不对：%+v", item)
	}
	put := func(body map[string]any) (out configcenter.ConfigItem) {
		t.Helper()
		c.h.API(http.MethodPut, c.base+"/items/"+item.ID, body, http.StatusOK, &out)
		return out
	}
	at := "/items/" + item.ID

	// 普通项改成敏感项：要重新填值，之后哪里都看不到明文。
	c.refused(http.MethodPut, at, map[string]any{"revision": 1, "key": "DB_PASS", "sensitive": true}, "value")
	c.refused(http.MethodPut, at, map[string]any{"revision": 1, "key": "DB_PASS", "sensitive": true, "value": ""}, "value")
	secret := put(map[string]any{"revision": 1, "key": "DB_PASS", "sensitive": true, "value": canary})
	if !secret.Sensitive || secret.Value != "" || secret.Revision != 2 {
		t.Fatalf("敏感项不对：%+v", secret)
	}
	c.refused(http.MethodPut, at, map[string]any{"revision": 2, "key": "DB_PASS", "serviceName": "orders", "sensitive": true}, "value")
	kept := put(map[string]any{"revision": 2, "key": "DB_PASSWORD", "sensitive": true, "description": "改名"})
	if kept.Revision != 3 || kept.Key != "DB_PASSWORD" {
		t.Fatalf("改名后不对：%+v", kept)
	}
	for _, path := range []string{at, at + "/history", "/items?q=" + canary, "/items"} {
		if body := c.status(http.MethodGet, path, nil, http.StatusOK); strings.Contains(body, canary) {
			t.Fatalf("%s 露出了敏感值", path)
		}
	}
	var stored []byte
	if err := c.h.DB.QueryRow(`SELECT secret FROM config_items WHERE environment_id=$1 AND id=$2 AND value=''`, c.h.EnvID, item.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if plain, err := keyring.OpenCredential(sampleproduct.CredentialKey, configcenter.ItemSecretOwner(c.h.EnvID, item.ID), stored); err != nil || plain != canary {
		t.Fatalf("改名后密文丢了：%q %v", plain, err)
	}
	var shown configcenter.ConfigItemSecret
	c.h.API(http.MethodPost, c.base+at+"/reveal", nil, http.StatusOK, &shown)
	if shown.Revision != kept.Revision || shown.Value != canary || c.audits("config.item.reveal") != 1 {
		t.Fatalf("看明文不对，或没有记审计")
	}

	// 改回普通项必须重新填，不能借此看到原来的值。
	c.refused(http.MethodPut, at, map[string]any{"revision": 3, "key": "DB_PASSWORD"}, "value")
	open := put(map[string]any{"revision": 3, "key": "DB_PASSWORD", "value": ""})
	if open.Sensitive || open.Value != "" || open.Revision != 4 {
		t.Fatalf("改回普通项不对：%+v", open)
	}
	c.status(http.MethodPost, at+"/reveal", nil, http.StatusConflict)
	var history configcenter.ConfigItemRevisionPage
	c.h.API(http.MethodGet, c.base+at+"/history?pageSize=3", nil, http.StatusOK, &history)
	if history.Total != 4 || len(history.Items) != 3 || history.Items[0].Revision != 4 || !history.Items[1].Sensitive || history.Items[1].Value != "" {
		t.Fatalf("历史不对：%+v", history)
	}
	if _, err := c.h.DB.Exec(`UPDATE config_item_revisions SET value='x' WHERE environment_id=$1 AND item_id=$2`, c.h.EnvID, item.ID); err == nil {
		t.Fatal("历史不应能改")
	}

	c.status(http.MethodDelete, at, nil, http.StatusOK)
	for _, path := range []string{at, at + "/history"} {
		c.status(http.MethodGet, path, nil, http.StatusNotFound)
	}
	c.status(http.MethodDelete, at, nil, http.StatusNotFound)
	c.status(http.MethodPut, at, map[string]any{"revision": 4, "key": "K", "value": "v"}, http.StatusNotFound)
	if c.audits("config.item.create") != 1 || c.audits("config.item.update") != 3 || c.audits("config.item.delete") != 1 {
		t.Fatal("审计条数不对")
	}
}

func TestItemInputIsCheckedPostgres(t *testing.T) {
	c := newCenter(t)
	c.create(map[string]any{"key": "PORT", "value": "80"})
	label := c.label("网关")
	c.create(map[string]any{"key": "PORT", "value": "8080", "labelId": label.ID})
	c.refused(http.MethodPost, "/items", map[string]any{"key": "PORT", "value": "1"}, "key")
	c.refused(http.MethodPost, "/items", map[string]any{"key": "A", "value": "1", "labelId": "missing"}, "labelId")
	c.refused(http.MethodPost, "/items", map[string]any{"key": " ", "description": strings.Repeat("长", 501)}, "key", "value", "description")
	c.refused(http.MethodPost, "/items", map[string]any{"key": "A\nB", "value": "a\x00b"}, "key", "value")
	c.refused(http.MethodPost, "/items", map[string]any{"key": strings.Repeat("k", 257), "value": strings.Repeat("v", 64<<10+1)}, "key", "value")
	c.status(http.MethodPost, "/items", map[string]any{"key": "A", "value": "1", "type": "string"}, http.StatusBadRequest)
	if got := c.list(""); got.Total != 2 {
		t.Fatalf("被拒绝的请求写进了数据：%d", got.Total)
	}
}

func TestItemEditRefusesStaleRevisionPostgres(t *testing.T) {
	c := newCenter(t)
	item := c.create(map[string]any{"key": "A", "value": "0"})
	const writers = 6
	codes := make([]int, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			codes[i], _ = assettest.JSON(t, c.h, http.MethodPut, c.base+"/items/"+item.ID, map[string]any{"revision": 1, "key": "A", "value": fmt.Sprint(i + 1)})
		})
	}
	wg.Wait()
	slices.Sort(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusConflict || codes[writers-1] != http.StatusConflict {
		t.Fatalf("同一个修订号只能保存一次：%v", codes)
	}
}

func TestLabelsPostgres(t *testing.T) {
	c := newCenter(t)
	label := c.label("订单")
	c.refused(http.MethodPost, "/labels", map[string]any{"name": "订单"}, "name")
	c.refused(http.MethodPost, "/labels", map[string]any{"name": "环境参数"}, "name")
	c.refused(http.MethodPost, "/labels", map[string]any{"name": ""}, "name")
	var renamed configcenter.ConfigLabel
	c.h.API(http.MethodPut, c.base+"/labels/"+label.ID, map[string]any{"name": "订单中心", "description": "说明"}, http.StatusOK, &renamed)
	if renamed.Name != "订单中心" || renamed.Description != "说明" {
		t.Fatalf("改名结果不对：%+v", renamed)
	}
	c.status(http.MethodPut, "/labels/none", map[string]any{"name": "x"}, http.StatusNotFound)

	inLabel := c.create(map[string]any{"key": "HOST", "value": "a", "labelId": label.ID})
	other := c.create(map[string]any{"key": "HOST", "value": "b"})
	c.status(http.MethodDelete, "/labels/"+label.ID, nil, http.StatusConflict)
	c.status(http.MethodDelete, "/items/"+other.ID, nil, http.StatusOK)
	// 即使没有同名环境参数，删除仍不得改变部署默认值。
	c.status(http.MethodDelete, "/labels/"+label.ID, nil, http.StatusConflict)
	if got := c.list("scope=environment"); got.Total != 0 {
		t.Fatal("nonempty label moved")
	}
	c.status(http.MethodPut, "/items/"+inLabel.ID, map[string]any{"revision": 1, "key": "HOST", "value": "a"}, http.StatusOK)
	c.status(http.MethodDelete, "/labels/"+label.ID, nil, http.StatusOK)
	c.status(http.MethodDelete, "/labels/"+label.ID, nil, http.StatusNotFound)
	if got := c.list("scope=environment"); got.Total != 1 || got.Items[0].ID != inLabel.ID {
		t.Fatalf("显式移动到环境参数失败：%+v", got)
	}
	var history configcenter.ConfigItemRevisionPage
	at := "/items/" + inLabel.ID
	c.h.API(http.MethodGet, c.base+at+"/history", nil, http.StatusOK, &history)
	if history.Total != 2 || len(history.Items) != 2 || history.Items[0].Revision != 2 || history.Items[0].LabelName != "环境参数" || history.Items[1].LabelName != "订单中心" {
		t.Fatalf("移动后标签历史不对 %+v", history)
	}
	c.status(http.MethodPut, at, map[string]any{"revision": 1, "key": "HOST", "value": "stale"}, http.StatusConflict)
}

func TestBatchPreviewThenSavePostgres(t *testing.T) {
	c := newCenter(t)
	label := c.label("批量")
	in := func(key, value string, sensitive bool) configcenter.ConfigItem {
		return c.create(map[string]any{"key": key, "value": value, "sensitive": sensitive, "labelId": label.ID})
	}
	in("SAME", "1", false)
	changed := in("CHANGE", "old", false)
	in("KEEP", "keep-secret", true)
	replaced := in("REPLACE", "old-secret", true)
	c.create(map[string]any{"key": "NEW", "value": "别的标签里的同名键"})
	rows := []map[string]string{{"key": "SAME", "value": "1"}, {"key": "CHANGE", "value": "new"}, {"key": "KEEP", "value": ""}, {"key": "REPLACE", "value": "new-secret"}, {"key": "NEW", "value": "n"}}
	send := func(preview string) (out configcenter.ConfigItemBatchResult) {
		t.Helper()
		c.h.API(http.MethodPost, c.base+"/items/batch", map[string]any{"labelId": label.ID, "items": rows, "previewId": preview}, http.StatusOK, &out)
		return out
	}
	preview := send("")
	var actions []string
	for _, row := range preview.Items {
		actions = append(actions, row.Action)
	}
	if got := strings.Join(actions, ","); got != "same,update,keepSecret,replaceSecret,create" || preview.Saved || preview.PreviewID == "" || preview.Items[1].Before != "old" {
		t.Fatalf("预览不对：%+v", preview)
	}
	if got := c.list("labelId=" + label.ID); got.Total != 4 {
		t.Fatal("预览不应改数据")
	}

	c.h.API(http.MethodPut, c.base+"/labels/"+label.ID, map[string]string{"name": "新名称"}, http.StatusOK, nil)
	c.status(http.MethodPost, "/items/batch", map[string]any{"labelId": label.ID, "items": rows, "previewId": preview.PreviewID}, http.StatusConflict)
	preview = send("")
	// 预览之后别人改了其中一项，不能照旧预览保存。
	c.h.API(http.MethodPut, c.base+"/items/"+changed.ID, map[string]any{"revision": 1, "key": "CHANGE", "value": "other", "labelId": label.ID}, http.StatusOK, nil)
	c.status(http.MethodPost, "/items/batch", map[string]any{"labelId": label.ID, "items": rows, "previewId": preview.PreviewID}, http.StatusConflict)

	saved := send(send("").PreviewID)
	if !saved.Saved || c.audits("config.item.batch") != 1 {
		t.Fatalf("没有保存或没有记审计：%+v", saved)
	}
	var after configcenter.ConfigItem
	c.h.API(http.MethodGet, c.base+"/items/"+changed.ID, nil, http.StatusOK, &after)
	if after.Value != "new" || after.Revision != 3 {
		t.Fatalf("普通项没有更新：%+v", after)
	}
	var secret configcenter.ConfigItemSecret
	c.h.API(http.MethodPost, c.base+"/items/"+replaced.ID+"/reveal", nil, http.StatusOK, &secret)
	if secret.Value != "new-secret" {
		t.Fatalf("敏感项没有更新：%q", secret.Value)
	}
	var revisions int
	if err := c.h.DB.QueryRow(`SELECT count(*) FROM config_item_revisions WHERE environment_id=$1`, c.h.EnvID).Scan(&revisions); err != nil || revisions != 9 {
		t.Fatalf("历史 %d 条，应为 9：%v", revisions, err)
	}

	c.refused(http.MethodPost, "/items/batch", map[string]any{"items": []any{}}, "items")
	c.refused(http.MethodPost, "/items/batch", map[string]any{"items": []map[string]string{{"key": "A"}, {"key": ""}, {"key": "A"}}}, "items[1].key", "items[2].key")
	c.status(http.MethodPost, "/items/batch", map[string]any{"labelId": "none", "items": rows}, http.StatusNotFound)
}

func TestConfigCenterPermissionsPostgres(t *testing.T) {
	c := newCenter(t)
	item := c.create(map[string]any{"key": "SECRET", "value": "only-admin", "sensitive": true})
	reader, writer := c.as(perm.MemberLevelRead), c.as(perm.MemberLevelOperate)
	body := map[string]any{"key": "X", "value": "1"}
	reader.status(http.MethodGet, "/items", nil, http.StatusOK)
	reader.status(http.MethodPost, "/items", body, http.StatusForbidden)
	reader.status(http.MethodPost, "/items/batch", map[string]any{"items": []any{body}}, http.StatusForbidden)
	reader.status(http.MethodPost, "/labels", map[string]any{"name": "x"}, http.StatusForbidden)
	writer.status(http.MethodPost, "/items", body, http.StatusCreated)
	for _, who := range []center{reader, writer} {
		if raw := who.status(http.MethodPost, "/items/"+item.ID+"/reveal", nil, http.StatusForbidden); strings.Contains(raw, "only-admin") {
			t.Fatal("没有权限也看到了明文")
		}
	}
	// 别的环境看不到，也改不到。
	other := assettest.Environment(t, c.h, "cfg-other")
	elsewhere := c
	elsewhere.base = "/api/v1/environments/" + other + "/config-center"
	elsewhere.status(http.MethodGet, "/items/"+item.ID, nil, http.StatusNotFound)
	elsewhere.status(http.MethodDelete, "/items/"+item.ID, nil, http.StatusNotFound)
	if got := elsewhere.list(""); got.Total != 0 {
		t.Fatalf("别的环境看到了 %d 个", got.Total)
	}
}

// 先让总数查完，再在读取标签时提交新配置项，同一页的条目应与总数一致。
func TestConfigListSnapshotPostgres(t *testing.T) {
	c := newCenter(t)
	first := c.create(map[string]any{"key": "FIRST", "value": "1"})
	tx, err := c.h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("LOCK TABLE config_labels IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan *http.Response, 1)
	go func() { done <- c.h.DoRaw("GET", c.base+"/items", nil, nil) }()
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation='config_labels'::regclass AND mode='AccessShareLock' AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(until) {
			t.Fatal("列表没有读取标签")
		}
	}
	if _, err = tx.Exec(`INSERT INTO config_items(environment_id,id,key,value) VALUES($1,'two','SECOND','2')`, c.h.EnvID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	defer res.Body.Close()
	var page configcenter.ConfigItemPage
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&page) != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Errorf("混用了两次查询的结果 %+v", page)
	}
	if after := c.list(""); after.Total != 2 || len(after.Items) != 2 {
		t.Fatal("刷新后没有新配置项")
	}
}

func TestScopedConfigItemsAndBatchPostgres(t *testing.T) {
	c := newCenter(t)
	tag := c.label("实验")
	for _, scope := range []map[string]any{{}, {"labelId": tag.ID}, {"serviceName": "orders"}, {"serviceName": "billing"}} {
		scope["key"] = "PORT"
		scope["value"] = "8080"
		c.create(scope)
	}
	c.refused(http.MethodPost, "/items", map[string]any{"key": "PORT", "serviceName": "orders", "value": "42"}, "key")
	c.refused(http.MethodPost, "/items", map[string]any{"key": "PORT", "serviceName": "orders", "labelId": tag.ID, "value": "20"}, "serviceName")
	c.refused(http.MethodPost, "/items", map[string]any{"key": "PORT", "serviceName": "   ", "value": "20"}, "serviceName")
	for q, n := range map[string]int{"scope=environment": 1, "scope=service": 2, "scope=label": 1, "q=orders": 1, "serviceName=orders": 1, "q=PORT": 4} {
		if got := c.list(q); got.Total != n {
			t.Fatalf("scope %s: %d", q, got.Total)
		}
	}
	var labels configcenter.ConfigLabelList
	c.h.API(http.MethodGet, c.base+"/labels", nil, http.StatusOK, &labels)
	if labels.ServiceCount != 2 || labels.EnvironmentCount != 1 || labels.Items[0].ItemCount != 1 {
		t.Fatal(labels)
	}
	for _, q := range []string{"scope=other", "scope=environment&serviceName=orders", "scope=environment&labelId=other", "scope=service&labelId=other", "labelId=other&serviceName=orders"} {
		c.refused(http.MethodGet, "/items?"+q, nil, "scope")
	}
	rows := []map[string]string{{"key": "PORT", "value": "9000"}}
	body := map[string]any{"serviceName": "orders", "items": rows}
	var preview configcenter.ConfigItemBatchResult
	c.h.API(http.MethodPost, c.base+"/items/batch", body, http.StatusOK, &preview)
	body["previewId"] = preview.PreviewID
	body["serviceName"] = "billing"
	c.status(http.MethodPost, "/items/batch", body, http.StatusConflict)
	body["serviceName"] = "orders"
	c.status(http.MethodPost, "/items/batch", body, http.StatusOK)
	for _, row := range c.list("").Items {
		if row.ServiceName != "orders" {
			if row.Value != "8080" || row.Revision != 1 {
				t.Fatal("其他范围被覆盖")
			}
			continue
		}
		if row.Value != "9000" || row.Revision != 2 {
			t.Fatal(row)
		}
		var hist configcenter.ConfigItemRevisionPage
		c.h.API(http.MethodGet, c.base+"/items/"+row.ID+"/history", nil, http.StatusOK, &hist)
		if len(hist.Items) != 2 || hist.Items[0].ServiceName != "orders" || hist.Items[1].Value != "8080" {
			t.Fatal(hist)
		}
	}
}

func TestSharedSchemaParameterIsolationPostgres(t *testing.T) {
	a := newCenter(t)
	b := center{t, a.h, "/api/v1/environments/main/config-center"}
	for env, value := range map[string]string{"main": "other", a.h.EnvID: "here"} {
		if _, err := a.h.DB.Exec("INSERT INTO config_items(environment_id,id,key,value) VALUES ($1,'same','HOST',$2)", env, value); err != nil {
			t.Fatal(err)
		}
	}
	check := func(c center, want string) {
		t.Helper()
		page := c.list("")
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Value != want {
			t.Fatalf("%s: %+v", c.base, page)
		}
	}
	check(a, "here")
	check(b, "other")
	a.status(http.MethodPut, "/items/same", map[string]any{"revision": 1, "key": "HOST", "value": "changed"}, http.StatusOK)
	check(a, "changed")
	a.status(http.MethodDelete, "/items/same", nil, http.StatusOK)
	check(b, "other")
	// 部署确认只和来源环境的配置写入互斥。
	first, err := a.h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	if err := configcenter.LockChanges(t.Context(), first, a.h.EnvID); err != nil {
		t.Fatal(err)
	}
	second, err := a.h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback()
	if err := configcenter.LockParameters(t.Context(), second, "main"); err != nil {
		t.Fatal(err)
	}
	if err := configcenter.LockParameters(t.Context(), second, a.h.EnvID); err != configcenter.ErrParametersBusy {
		t.Fatalf("missing local lock: %v", err)
	}
}
