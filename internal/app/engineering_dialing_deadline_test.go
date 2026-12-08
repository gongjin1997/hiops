package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hiops/internal/gaiaprovider"
	"hiops/internal/store"
)

func TestEngineeringDialingReadsAcceptedReceiptAtDeadline(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id, state, want string
	}{
		{"observed", "1", "success"},
		{"pending", "0", "fail"},
		{"unavailable", "", "fail"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var starts, reads atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data portalInput
				switch r.URL.Path {
				case "/reports":
					starts.Add(1)
					data = portalInput{"id": tc.id}
				case "/reports/" + tc.id:
					reads.Add(1)
					if tc.state == "" {
						http.Error(w, "synthetic unavailability", http.StatusServiceUnavailable)
						return
					}
					data = portalInput{"state": tc.state, "totalNum": 1, "totalSuccessNum": 1}
				default:
					t.Error("unexpected provider route", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				json.NewEncoder(w).Encode(portalInput{"code": 200, "data": data})
			}))
			defer provider.Close()
			options := Options{AdminPassword: testEnvironmentPassword, Dialing: gaiaprovider.Reports{
				CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}",
			}}
			s, err := New(ctx, db, options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			h := s.Handler(nil)
			admin := loginProjectionUser(t, h, "admin")
			if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,$1,'1')`, tc.id); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES($1,$1,'main',$1,$1,'appDeploy','M2',1,'deploy','success',
 '{"delay":0,"interval":5,"maxtime":1,"config":{"gaiaTestConfig":"require","gaiaTest":{"appId":"main","reportName":"单次报告"}}}')`, tc.id); err != nil {
				t.Fatal(err)
			}
			var out portalInput
			identityRequest(t, h, "POST", engineeringAPI+"/start/test/single?projectId="+tc.id+"&deployLevel=M2&id="+tc.id, nil, admin, 200, &out)
			if !recSuccess(out) {
				t.Fatal(out)
			}
			if worked, err := s.processEngineering(ctx); err != nil || !worked {
				t.Fatalf("initial dispatch %t: %v", worked, err)
			}
			var watch, short bool
			if err := db.QueryRow(`SELECT state='watch', deadline-due < interval '100 milliseconds' FROM `+store.LegacyTablePrefix+`engineering_items WHERE service=$1`, tc.id).Scan(&watch, &short); err != nil || !watch || !short {
				t.Fatalf("test should have a one-interval observation budget: %t %t %v", watch, short, err)
			}
			if _, err := db.Exec(`UPDATE `+store.LegacyTablePrefix+`engineering_items SET due=clock_timestamp()-interval '1 second',deadline=clock_timestamp()-interval '1 second' WHERE service=$1`, tc.id); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			restart, err := New(ctx, db, options)
			if err != nil {
				t.Fatal(err)
			}
			defer restart.Close()
			if worked, err := restart.processEngineering(ctx); err != nil || !worked {
				t.Fatalf("restart observation %t: %v", worked, err)
			}
			var got string
			if err := db.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id=$1", tc.id).Scan(&got); err != nil || got != tc.want || starts.Load() != 1 || reads.Load() != 1 {
				t.Fatalf("after restart state=%s, starts=%d, reads=%d, err=%v; want %s,1,1", got, starts.Load(), reads.Load(), err, tc.want)
			}
			if worked, err := restart.processEngineering(ctx); err != nil || worked || starts.Load() != 1 || reads.Load() != 1 {
				t.Fatalf("terminal work repeated %t: %v", worked, err)
			}
		})
	}
}
