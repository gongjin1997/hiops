package legacyappreport

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type reportOracle struct {
	URL     string
	mu      sync.RWMutex
	docs    []document
	queries int
}

func startReportOracle(t *testing.T) *reportOracle {
	t.Helper()
	cp := os.Getenv("LIVEOPS_APPREPORT_ORACLE_CLASSPATH")
	if cp == "" {
		t.Log("set LIVEOPS_APPREPORT_ORACLE_CLASSPATH via testdata/run-parity to compare the released controllers")
		return nil
	}
	o := &reportOracle{}
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := o.search(w, r); err != nil {
			t.Errorf("unexpected search request from released DAO: %v", err)
			http.Error(w, "unexpected search fixture request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(es.Close)
	_, port, err := net.SplitHostPort(es.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	portFile := filepath.Join(dir, "port")
	logFile := filepath.Join(dir, "oracle.log")
	logConfig := filepath.Join(dir, "logback-test.xml")
	if err := os.WriteFile(logConfig, []byte(`<configuration><root level="OFF"/></configuration>`), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	cmd := exec.Command("java", "-Duser.timezone=UTC", "-Dlogback.configurationFile="+logConfig, "-cp", cp, "legacyappreport.oracle.AppReportOracle", port, dir, portFile)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(logFile)
			t.Logf("released report oracle log:\n%s", b)
		}
		if err := cmd.Process.Kill(); err == nil {
			<-done
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(portFile)
		if p, err := strconv.Atoi(string(b)); err == nil && p > 0 && p <= 65535 {
			o.URL = "http://127.0.0.1:" + string(b)
			t.Cleanup(func() {
				o.mu.RLock()
				defer o.mu.RUnlock()
				if o.queries == 0 {
					t.Error("the original fixture did not exercise any released DAO search")
				} else {
					t.Logf("validated %d search requests from released DAOs", o.queries)
				}
			})
			return o
		}
		select {
		case err := <-done:
			t.Fatalf("released Spring controller startup: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatal("released Spring controller did not open a loopback port")
	return nil
}

func (o *reportOracle) setDocuments(docs []document) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.docs = docs
}

type searchRequest struct {
	From  int             `json:"from"`
	Size  int             `json:"size"`
	Query json.RawMessage `json:"query"`
	Sort  []map[string]struct {
		Order string `json:"order"`
	} `json:"sort"`
}

func (o *reportOracle) search(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Elastic-Product", "Elasticsearch")
	if r.URL.Path == "/" {
		_, err := fmt.Fprint(w, `{"name":"fixture","cluster_name":"report-fixture","cluster_uuid":"synthetic","version":{"number":"7.10.2","build_flavor":"default","build_type":"tar","build_hash":"synthetic","build_date":"2025-01-01T00:00:00Z","build_snapshot":false,"lucene_version":"8.7.0","minimum_wire_compatibility_version":"6.8.0","minimum_index_compatibility_version":"6.0.0-beta1"},"tagline":"You Know, for Search"}`)
		return err
	}
	family := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/_search")
	var sortField, filterField string
	var limit int
	switch family {
	case appModel:
		sortField, filterField, limit = "lasteUpadteDate", "amType", 9999
	case appJob:
		sortField, filterField, limit = "createDate", "appId", 9999
	case resModel:
		sortField, limit = "createTime", 9999
	case resStack:
		sortField, filterField, limit = "createTime", "appId", 10
	default:
		return fmt.Errorf("unsupported index path %q", r.URL.Path)
	}
	if r.Method != http.MethodPost || r.URL.Path != "/"+family+"/_search" {
		return fmt.Errorf("unsupported search %s %s", r.Method, r.URL.Path)
	}
	var request searchRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		return err
	}
	if request.From != 0 || request.Size != limit || len(request.Sort) != 1 || len(request.Sort[0]) != 1 || request.Sort[0][sortField].Order != "desc" {
		return fmt.Errorf("%s search window from=%d size=%d sort=%+v", family, request.From, request.Size, request.Sort)
	}
	term, err := findSearchTerms(request.Query)
	if err != nil {
		return err
	}
	if filterField == "" && len(term) != 0 || filterField != "" && (len(term) != 1 || term[filterField] == "") {
		return fmt.Errorf("%s term filters = %v, required %q", family, term, filterField)
	}
	type hit struct {
		Index       string          `json:"_index"`
		ID          string          `json:"_id"`
		Score       *float64        `json:"_score"`
		Version     int             `json:"_version"`
		SeqNo       int             `json:"_seq_no"`
		PrimaryTerm int             `json:"_primary_term"`
		Source      json.RawMessage `json:"_source"`
		Sort        []*string       `json:"sort"`
	}
	o.mu.Lock()
	docs := o.docs
	o.queries++
	o.mu.Unlock()
	hits := make([]hit, 0)
	for _, doc := range docs {
		if doc.family != family {
			continue
		}
		var fields map[string]*string
		if err := json.Unmarshal(doc.payload, &fields); err != nil {
			return err
		}
		if filterField != "" {
			value := fields[filterField]
			if value == nil || *value != term[filterField] {
				continue
			}
		}
		hits = append(hits, hit{Index: family, ID: doc.id, Version: 1, PrimaryTerm: 1, Source: doc.payload, Sort: []*string{fields[sortField]}})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i].Sort[0], hits[j].Sort[0]
		return a != nil && (b == nil || *a > *b)
	})
	total := len(hits)
	if total > limit {
		hits = hits[:limit]
	}
	return json.NewEncoder(w).Encode(map[string]any{
		"took": 1, "timed_out": false,
		"_shards": map[string]int{"total": 1, "successful": 1, "failed": 0, "skipped": 0},
		"hits": map[string]any{
			"total": map[string]any{"value": total, "relation": "eq"}, "max_score": nil, "hits": hits,
		},
	})
}

func findSearchTerms(query json.RawMessage) (map[string]string, error) {
	var node struct {
		Bool struct {
			Must    []json.RawMessage `json:"must"`
			MustNot []json.RawMessage `json:"must_not"`
			Should  []json.RawMessage `json:"should"`
			Filter  []json.RawMessage `json:"filter"`
		} `json:"bool"`
		Term map[string]struct {
			Value string `json:"value"`
		} `json:"term"`
	}
	if err := json.Unmarshal(query, &node); err != nil {
		return nil, err
	}
	if len(node.Bool.MustNot)+len(node.Bool.Should)+len(node.Bool.Filter) != 0 {
		return nil, fmt.Errorf("unexpected bool condition %s", query)
	}
	terms := make(map[string]string)
	for field, clause := range node.Term {
		terms[field] = clause.Value
	}
	for _, child := range node.Bool.Must {
		nested, err := findSearchTerms(child)
		if err != nil {
			return nil, err
		}
		for field, value := range nested {
			if _, exists := terms[field]; exists {
				return nil, fmt.Errorf("duplicate term for %q", field)
			}
			terms[field] = value
		}
	}
	return terms, nil
}
