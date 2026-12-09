package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
)

func TestSimultaneousReleaseAndConfigWriters(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, e := New(ctx, db, Options{AdminPassword: "isolation-test-password"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('n','main','fixture','staging','local','test');
 INSERT INTO `+store.LegacyTablePrefix+`config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('cfg','main','main','staging','staging','settings','release',1);
 INSERT INTO `+store.LegacyTablePrefix+`config_revision(file_id,revision,version_id,contents,content_encoding) VALUES('cfg',1,'v1',convert_to('old','UTF8'),'utf8')`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('art','main','main','release','software','1','file',$1,octet_length($2::bytea),'inline','inline://art','Release',$2::bytea)", tokenDigest("bytes"), []byte("bytes"))
	if e != nil {
		t.Fatal(e)
	}
	input := releaseInput{Name: "并发验证", Application: "service", Environment: "staging", ArtifactID: "art", ConfigVersionID: "v1", NodeIDs: []string{"n"}}
	const n = 16
	start := make(chan struct{})
	type result struct {
		id      string
		created bool
		err     error
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id, fresh, e := s.createReleaseTransaction(ctx, "main", "initial-admin", "same-key", "same-digest", input)
			results <- result{id, fresh, e}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	unique := map[string]bool{}
	fresh := 0
	for v := range results {
		if v.err != nil {
			t.Fatal(v.err)
		}
		unique[v.id] = true
		if v.created {
			fresh++
		}
	}
	if len(unique) != 1 || fresh != 1 {
		t.Fatalf("releases=%d first acceptances=%d", len(unique), fresh)
	}
	_, _, e = s.createReleaseTransaction(ctx, "main", "initial-admin", "same-key", "different", input)
	var conflict *releaseError
	if !errors.As(e, &conflict) || conflict.Status != 409 {
		t.Fatalf("unexpected replay %v", e)
	}
	api := httptest.NewServer(s.Handler(nil))
	defer api.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	send := func(method, p string, v any) (int, error) {
		raw, _ := json.Marshal(v)
		r, _ := http.NewRequest(method, api.URL+httpx.LegacyPrefix+"/api/v1"+p, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		attachTestCSRF(client, r)
		resp, e := client.Do(r)
		if e != nil {
			return 0, e
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, e := send("POST", "/login", map[string]string{"username": "admin", "password": "isolation-test-password"}); e != nil || code != 200 {
		t.Fatal(code, e)
	}
	start = make(chan struct{})
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, _ := send("PUT", "/environments/main/configs/cfg", map[string]any{"expectedVersion": 1, "content": string(rune('a' + i))})
			codes <- code
		}(i)
	}
	close(start)
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for c := range codes {
		counts[c]++
	}
	if counts[200] != 1 || counts[409] != n-1 {
		t.Fatalf("version arbitration: %v", counts)
	}
	var versions, taskCount int
	if e = db.QueryRow("SELECT (SELECT count(*) FROM "+store.LegacyTablePrefix+"config_revision WHERE file_id='cfg'),(SELECT count(*) FROM relay_release_tasks)").Scan(&versions, &taskCount); e != nil || versions != 2 || taskCount != 1 {
		t.Fatalf("versions=%d tasks=%d: %v", versions, taskCount, e)
	}
}
