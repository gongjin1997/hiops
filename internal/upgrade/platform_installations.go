package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// Service owns platform installation recording and offline platform upgrade orchestration.
type Service struct {
	DB               *sql.DB
	Source           Source
	AccountAdmin     func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	LockLocalSession func(*http.Request, *sql.Tx, string, bool) (string, bool, error)
	CheckClearRisk   func(*http.Request, *sql.Tx, string, string) error
	AccountEvent     func(context.Context, *sql.Tx, string, string, string) error
}

const InstallationAPI = httpx.LegacyPrefix + "/model/api/platform"
const InstallationSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `platform_installs(
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,id text NOT NULL UNIQUE,digest text NOT NULL CHECK(length(digest)=64),schema_version integer NOT NULL,
 build_version text NOT NULL,registered timestamptz NOT NULL DEFAULT clock_timestamp(),hidden boolean NOT NULL DEFAULT false);`

// Record the executable that actually bound the HTTP listener and opened the
// migrated database. Repeated starts of the same image do not add observations.
// A return to an earlier image after a different release is a distinct event.
func (s *Service) RecordRunningInstallation(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err = io.Copy(sum, f); err != nil {
		return err
	}
	return s.RecordInstallDigest(ctx, hex.EncodeToString(sum.Sum(nil)))
}
func (s *Service) RecordInstallDigest(ctx context.Context, digest string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901672)"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH schema_head AS (SELECT max(version) AS version FROM relay_schema_versions),
 last_install AS (SELECT digest,schema_version FROM `+store.LegacyTablePrefix+`platform_installs ORDER BY seq DESC LIMIT 1)
 INSERT INTO `+store.LegacyTablePrefix+`platform_installs(id,digest,schema_version,build_version)
 SELECT replace(gen_random_uuid()::text,'-',''),$1,version,format('Go %s+%s',version,left($1,12)) FROM schema_head
 WHERE NOT EXISTS(SELECT 1 FROM last_install WHERE digest=$1 AND schema_version=version)`, digest)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func hiopsComponent() httpx.PortalInput {
	return httpx.PortalInput{"serviceType": httpx.LegacyUpgradeAppValue, "serviceId": httpx.LegacyUpgradeAppValue, "projectId": httpx.LegacyUpgradeAppValue, "projectName": "Hand Infra OPS Go 服务", "healthyUrl": "/readyz"}
}

const installFields = `id,seq AS sort,build_version AS version,build_version AS "kittingVersion",'Go 服务已启动并连接业务库' AS description,
 true AS "` + httpx.LegacyUpgradeFieldUpdate + `",false AS "` + httpx.LegacyUpgradeFieldExternal + `",'success' AS status,'end' AS stage,15 AS "stageNum",'success' AS "stageStatus",
 '` + httpx.LegacyUpgradeAppValue + `' AS "` + httpx.LegacyUpgradeFieldApps + `",'system' AS userid,registered AS "beginTime",registered AS "endTime",registered AS "updateTime",schema_version AS "schemaVersion",digest AS "binarySha256"`

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	s.registerPlatformUpgrade(m)
	for _, op := range []struct{ method, path string }{{"GET", "/serviceList"}, {"GET", "/updateLog"}, {"GET", "/getDeoloyServiceList/{projectId}"}, {"GET", "/projectLog/{projectId}"}, {"DELETE", "/clear/{projectId}"}} {
		m.HandleFunc(op.method+" "+InstallationAPI+op.path, func(w http.ResponseWriter, r *http.Request) {
			a, ok := s.AccountAdmin(w, r)
			if !ok {
				return
			}
			txOptions := &sql.TxOptions{}
			if op.method == "GET" {
				txOptions.ReadOnly = true
				txOptions.Isolation = sql.LevelRepeatableRead
			}
			tx, err := s.DB.BeginTx(r.Context(), txOptions)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			defer tx.Rollback()
			var data any
			switch op.path {
			case "/serviceList":
				data = []httpx.PortalInput{hiopsComponent()}
			case "/updateLog":
				data, err = installationPage(tx, r)
			case "/clear/{projectId}":
				_, admin, e := s.LockLocalSession(r, tx, a.ID, false)
				if e != nil {
					err = e
					break
				}
				if !admin {
					httpx.Fail(w, 403, "平台管理权限已变更")
					return
				}
				if e = s.CheckClearRisk(r, tx, a.ID, r.PathValue("projectId")); e != nil {
					var denied *httpx.ReleaseError
					if errors.As(e, &denied) {
						httpx.Fail(w, denied.Status, denied.Message)
						return
					}
					err = e
					break
				}
				res, e := tx.ExecContext(r.Context(), "UPDATE "+store.LegacyTablePrefix+"platform_installs SET hidden=true WHERE id=$1 AND NOT hidden", r.PathValue("projectId"))
				if e != nil {
					err = e
					break
				}
				n, e := res.RowsAffected()
				if e != nil {
					err = e
					break
				}
				if n == 0 {
					if err = clearUpgradeHistory(tx, r, r.PathValue("projectId"), a.ID); err != nil {
						break
					}
				}
				err = s.AccountEvent(r.Context(), tx, a.ID, a.ID, "platform.installation.clear."+r.PathValue("projectId"))
			default:
				var info json.RawMessage
				err = tx.QueryRowContext(r.Context(), "SELECT row_to_json(t) FROM (SELECT "+installFields+" FROM "+store.LegacyTablePrefix+"platform_installs WHERE id=$1 AND NOT hidden) t", r.PathValue("projectId")).Scan(&info)
				if errors.Is(err, sql.ErrNoRows) {
					data, err = platformUpgradeDetail(tx, r, r.PathValue("projectId"), op.path == "/getDeoloyServiceList/{projectId}")
				} else if err == nil {
					if op.path == "/getDeoloyServiceList/{projectId}" {
						data = []httpx.PortalInput{hiopsComponent()}
					} else {
						var logs []json.RawMessage
						logs, err = store.ProjectRows(r.Context(), tx, `SELECT i.id AS "projectId",i.seq AS id,'end' AS stage,15 AS "stageNum",'success' AS status,
 format('Go 服务就绪，数据库版本 %s，发行文件 SHA-256 %s',i.schema_version,i.digest) AS "logText",'system' AS userid,i.registered AS "createTime",i.registered AS "updateTime"
 FROM `+store.LegacyTablePrefix+`platform_installs i WHERE i.id=$1`, r.PathValue("projectId"))
						data = httpx.PortalInput{"info": info, "logs": logs}
					}
				}
			}
			if errors.Is(err, sql.ErrNoRows) {
				wire.Write(w, r, wire.Response{Code: "5000", Message: "升级记录不存在"})
				return
			}
			var bad *httpx.ReleaseError
			if errors.As(err, &bad) {
				wire.Write(w, r, wire.Response{Code: "5000", Message: bad.Message})
				return
			}
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			wire.Write(w, r, wire.Response{Code: "200", Message: "SUCCESS", Data: data})
		})
	}
}
func installationPage(tx *sql.Tx, r *http.Request) (httpx.PortalInput, error) {
	q := r.URL.Query()
	page, size := int64(1), int64(10)
	for key, n := range map[string]*int64{"pageNum": &page, "pageSize": &size} {
		if raw := q.Get(key); raw != "" {
			v, e := strconv.ParseInt(raw, 10, 32)
			if e != nil || v < 1 {
				return nil, &httpx.ReleaseError{Status: 422, Message: "分页参数无效"}
			}
			*n = v
		}
	}
	source := installHistorySource()
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*)"+source, q.Get("status")).Scan(&total); err != nil {
		return nil, err
	}
	rows, err := store.ProjectRows(r.Context(), tx, `SELECT *`+source+` ORDER BY "beginTime" DESC,sort DESC,id LIMIT $2 OFFSET $3`, q.Get("status"), size, (page-1)*size)
	return httpx.PortalInput{"list": rows, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}, err
}
