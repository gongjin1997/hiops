package workflow_test

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// Only once=1 requests a single batch. A subscription must finish the
// entire backlog when a project is already accepted or abandoned.
func TestDeliveryEventCatchupPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	var p workflow.Project
	h.API("POST", base, map[string]any{"name": "events", "scenario": workflow.ScenarioDialingTest, "product": "sample"}, 201, &p)
	path := base + "/" + p.ID + "/events"
	h.HTTP.Client().Timeout = 12 * time.Second
	for _, query := range []string{"after=-1", "after=bad", "after=1&after=2", "after=9223372036854775808", "lastEventId=1", "after=%xx", "after="} {
		res := h.DoRaw(http.MethodGet, path+"?once=1&"+query, nil, nil)
		res.Body.Close()
		if res.StatusCode != 400 || strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
			t.Errorf("无效续读条件 %q 仍进入订阅，状态 %d", query, res.StatusCode)
		}
	}

	var initial int64
	if err := h.DB.QueryRowContext(t.Context(), "SELECT max(seq) FROM delivery_v2_events WHERE project_id=$1", p.ID).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, `INSERT INTO delivery_v2_events(seq,project_id,environment_id,event_type)
 SELECT $1::bigint+2*i,$2,$3,'item.updated' FROM generate_series(1,205) i`, initial, p.ID, h.EnvID)
	addOtherProject(t, h)
	planExec(t, h.DB, `INSERT INTO delivery_v2_events(seq,project_id,environment_id,event_type)
 VALUES($1,'other-p','other','foreign')`, initial+411)
	at := func(i int) string { return strconv.FormatInt(initial+int64(2*i), 10) }
	for _, tc := range []struct {
		name, status, query, last string
		seen, want                int
	}{
		{"one page", "draft", "?once=1&after=" + at(0), "", 0, 100},
		{"terminal page", "accepted", "?once=1&after=" + at(100), "", 100, 100},
		{"accepted", "accepted", "?after=" + at(0), "", 0, 205},
		{"query", "accepted", "?after=" + at(5), "", 5, 200},
		{"header precedence", "abandoned", "?after=" + at(4), at(100), 100, 105},
		{"current", "abandoned", "", at(205), 205, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planExec(t, h.DB, "UPDATE delivery_v2_projects SET status=$2 WHERE id=$1", p.ID, tc.status)
			headers := map[string]string{}
			if tc.last != "" {
				headers["Last-Event-ID"] = tc.last
			}
			res := h.DoRaw(http.MethodGet, path+tc.query, nil, headers)
			defer res.Body.Close()
			raw, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 {
				t.Fatalf("stream status=%d err=%v", res.StatusCode, err)
			}
			n := 0
			for frame := range strings.SplitSeq(string(raw), "\n\n") {
				if frame == "" {
					continue
				}
				n++
				if !strings.HasPrefix(frame, fmt.Sprintf("id: %s\nevent: item.updated\n", at(tc.seen+n))) {
					t.Fatalf("wrong frame at position %d", n)
				}
			}
			if n != tc.want {
				t.Fatalf("got %d events, want %d", n, tc.want)
			}
		})
	}
}
