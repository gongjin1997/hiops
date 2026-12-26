package observe_test

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"hiops/internal/observe"
	"hiops/internal/testkit"
)

func checkResultDB(t testing.TB) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(t.Context(), `
 CREATE TABLE projects(id text PRIMARY KEY);
 INSERT INTO projects VALUES ('env');`+observe.ServiceCheckSchema+`
 INSERT INTO observe_check_runs(id,project_id,trigger_type,status) VALUES('run','env','periodic','running')`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestCheckResultsBatchPostgres(t *testing.T) {
	db := checkResultDB(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `
 CREATE TABLE insert_sizes(n int);
 CREATE FUNCTION count_rows() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   INSERT INTO insert_sizes SELECT count(*) FROM inserted;
   RETURN NULL;
 END$$;
 CREATE TRIGGER count_results AFTER INSERT ON observe_check_results
 REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION count_rows();
 CREATE FUNCTION change_rows() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   IF NEW.target_host='skip' THEN RETURN NULL; END IF;
   IF NEW.target_host='gap' THEN PERFORM nextval(pg_get_serial_sequence('observe_check_results','id')); END IF;
   RETURN NEW;
 END$$;
 CREATE TRIGGER gaps BEFORE INSERT ON observe_check_results FOR EACH ROW EXECUTE FUNCTION change_rows()`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 30, 0, 123456000, time.FixedZone("test", 3600*8))
	one := observe.CheckResult{CheckID: "probe", CheckName: "探测", CheckType: "tcp", Executor: "node", TargetHost: "one", Attempt: 1, Verdict: "passed", CheckedAt: at}
	results := []observe.CheckResult{
		one,
		{CheckID: "probe", CheckName: "检查", CheckType: "http", Executor: "node", TargetHost: "gap", Attempt: 2,
			Verdict: "failed", DurationMS: 9007199254740993, StatusCode: 503, Message: "失败，\n\"NULL\" {x} \\", Detail: map[string]any{"name": "值", "flag": true}, CheckedAt: at},
		{CheckName: "未接入", TargetHost: "NULL", Executor: "node", Attempt: 3, Verdict: "timeout"},
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, batch := range [][]observe.CheckResult{nil, results[:1], results[1:]} {
		if err := observe.AppendCheckResultsTx(ctx, tx, "run", batch); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var sizes string
	if err := db.QueryRowContext(ctx, "SELECT string_agg(n::text,',' ORDER BY n) FROM insert_sizes").Scan(&sizes); err != nil || sizes != "1,2" {
		t.Fatalf("expected one insert per non-empty batch, got %q err=%v", sizes, err)
	}
	svc := &observe.Service{DB: db}
	run, err := svc.GetCheckRun(ctx, "env", "run")
	if err != nil || len(run.Results) != len(results) {
		t.Fatalf("got %d results err=%v", len(run.Results), err)
	}
	for i, saved := range run.Results {
		want := results[i]
		if want.ID == 0 || want.RunID != "run" || want.CheckedAt.IsZero() || saved.ID != want.ID || saved.RunID != want.RunID ||
			saved.CheckName != want.CheckName || saved.CheckID != want.CheckID || saved.CheckType != want.CheckType || saved.TargetHost != want.TargetHost ||
			saved.Attempt != want.Attempt || saved.Verdict != want.Verdict || saved.Executor != want.Executor || saved.DurationMS != want.DurationMS ||
			saved.StatusCode != want.StatusCode || saved.Message != want.Message || saved.CheckedAt.Sub(want.CheckedAt).Abs() > time.Microsecond ||
			len(saved.Detail) != len(want.Detail) || len(want.Detail) != 0 && !reflect.DeepEqual(saved.Detail, want.Detail) {
			t.Fatalf("result %d does not match inserted row", i)
		}
	}
	if results[2].ID == results[1].ID+1 {
		t.Fatal("expected a gap in the sequence")
	}
	failed, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer failed.Rollback()
	omitted := []observe.CheckResult{one, one, one}
	omitted[1].TargetHost = "skip"
	if err := observe.AppendCheckResultsTx(ctx, failed, "run", omitted); err == nil {
		t.Fatal("accepted incomplete results")
	}
	for _, r := range omitted {
		if r.ID != 0 {
			t.Fatal("returned an ID for an incomplete batch")
		}
	}
}

func BenchmarkCheckResultsPostgres(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			ctx := b.Context()
			db := checkResultDB(b)
			results := make([]observe.CheckResult, size)
			for i := range results {
				results[i] = observe.CheckResult{CheckID: "probe", CheckName: "服务检查", CheckType: "tcp", Executor: "node",
					TargetHost: fmt.Sprintf("host-%d", i), Attempt: 1, Verdict: "passed", CheckedAt: time.Now(), DurationMS: int64(i)}
			}
			b.ReportAllocs()
			for b.Loop() {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					b.Fatal(err)
				}
				err = observe.AppendCheckResultsTx(ctx, tx, "run", results)
				if rbErr := tx.Rollback(); rbErr != nil {
					b.Fatal(rbErr)
				}
				if err != nil {
					b.Fatal(err)
				}
				if results[size-1].ID == 0 {
					b.Fatal("missing result ID")
				}
			}
		})
	}
}
