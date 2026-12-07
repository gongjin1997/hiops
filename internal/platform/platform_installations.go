package platform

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

	"liveops/internal/legacymodel"
)

const installationAPI = "/liveops/model/api/platform"
const installationSchema = `CREATE TABLE liveops_platform_installs(
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,id text NOT NULL UNIQUE,digest text NOT NULL CHECK(length(digest)=64),schema_version integer NOT NULL,
 build_version text NOT NULL,registered timestamptz NOT NULL DEFAULT clock_timestamp(),hidden boolean NOT NULL DEFAULT false);`

// Record the executable that actually bound the HTTP listener and opened the
// migrated database. Repeated starts of the same image do not add observations.
// A return to an earlier image after a different release is a distinct event.
func (s *Server) RecordRunningInstallation(ctx context.Context) error {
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
	return s.recordInstallDigest(ctx, hex.EncodeToString(sum.Sum(nil)))
}
func (s *Server) recordInstallDigest(ctx context.Context, digest string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901672)"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH schema_head AS (SELECT max(version) AS version FROM relay_schema_versions),
 last_install AS (SELECT digest,schema_version FROM liveops_platform_installs ORDER BY seq DESC LIMIT 1)
 INSERT INTO liveops_platform_installs(id,digest,schema_version,build_version)
 SELECT replace(gen_random_uuid()::text,'-',''),$1,version,format('Go %s+%s',version,left($1,12)) FROM schema_head
 WHERE NOT EXISTS(SELECT 1 FROM last_install WHERE digest=$1 AND schema_version=version)`, digest)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func liveopsComponent() portalInput {
	return portalInput{"serviceType": "liveops", "serviceId": "liveops", "projectId": "liveops", "projectName": "LiveOps Go 服务", "healthyUrl": "/readyz"}
}

const installFields = `id,seq AS sort,build_version AS version,build_version AS "kittingVersion",'Go 服务已启动并连接业务库' AS description,
 true AS "updateLiveops",false AS "updateCsb",'success' AS status,'end' AS stage,15 AS "stageNum",'success' AS "stageStatus",
 'liveops' AS "liveopsApps",'system' AS userid,registered AS "beginTime",registered AS "endTime",registered AS "updateTime",schema_version AS "schemaVersion",digest AS "binarySha256"`

func (s *Server) registerInstallHistory(m *http.ServeMux) {
	s.registerPlatformUpgrade(m)
	for _, op := range []struct{ method, path string }{{"GET", "/serviceList"}, {"GET", "/updateLog"}, {"GET", "/getDeoloyServiceList/{projectId}"}, {"GET", "/projectLog/{projectId}"}, {"DELETE", "/clear/{projectId}"}} {
		m.HandleFunc(op.method+" "+installationAPI+op.path, func(w http.ResponseWriter, r *http.Request) {
			a, ok := s.accountAdmin(w, r)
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
				internalError(w, err)
				return
			}
			defer tx.Rollback()
			var data any
			switch op.path {
			case "/serviceList":
				data = []portalInput{liveopsComponent()}
			case "/updateLog":
				data, err = installationPage(tx, r)
			case "/clear/{projectId}":
				_, admin, e := lockLocalSession(r, tx, a.ID, false)
				if e != nil {
					err = e
					break
				}
				if !admin {
					fail(w, 403, "平台管理权限已变更")
					return
				}
				if e = checkOperationRisk(r, tx, a.ID, s.legacyProject(), riskClearInstallation, r.PathValue("projectId")); e != nil {
					var denied *releaseError
					if errors.As(e, &denied) {
						fail(w, denied.status, denied.message)
						return
					}
					err = e
					break
				}
				res, e := tx.ExecContext(r.Context(), "UPDATE liveops_platform_installs SET hidden=true WHERE id=$1 AND NOT hidden", r.PathValue("projectId"))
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
				err = accountEvent(r.Context(), tx, a.ID, a.ID, "platform.installation.clear."+r.PathValue("projectId"))
			default:
				var info json.RawMessage
				err = tx.QueryRowContext(r.Context(), "SELECT row_to_json(t) FROM (SELECT "+installFields+" FROM liveops_platform_installs WHERE id=$1 AND NOT hidden) t", r.PathValue("projectId")).Scan(&info)
				if errors.Is(err, sql.ErrNoRows) {
					data, err = platformUpgradeDetail(tx, r, r.PathValue("projectId"), op.path == "/getDeoloyServiceList/{projectId}")
				} else if err == nil {
					if op.path == "/getDeoloyServiceList/{projectId}" {
						data = []portalInput{liveopsComponent()}
					} else {
						var logs []json.RawMessage
						logs, err = projectRows(r.Context(), tx, `SELECT i.id AS "projectId",i.seq AS id,'end' AS stage,15 AS "stageNum",'success' AS status,
 format('Go 服务就绪，数据库版本 %s，发行文件 SHA-256 %s',i.schema_version,i.digest) AS "logText",'system' AS userid,i.registered AS "createTime",i.registered AS "updateTime"
 FROM liveops_platform_installs i WHERE i.id=$1`, r.PathValue("projectId"))
						data = portalInput{"info": info, "logs": logs}
					}
				}
			}
			if errors.Is(err, sql.ErrNoRows) {
				legacymodel.Write(w, r, legacymodel.Response{Code: "5000", Message: "升级记录不存在"})
				return
			}
			var bad *releaseError
			if errors.As(err, &bad) {
				legacymodel.Write(w, r, legacymodel.Response{Code: "5000", Message: bad.message})
				return
			}
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				internalError(w, err)
				return
			}
			legacymodel.Write(w, r, legacymodel.Response{Code: "200", Message: "SUCCESS", Data: data})
		})
	}
}
func installationPage(tx *sql.Tx, r *http.Request) (portalInput, error) {
	q := r.URL.Query()
	page, size := int64(1), int64(10)
	for key, n := range map[string]*int64{"pageNum": &page, "pageSize": &size} {
		if raw := q.Get(key); raw != "" {
			v, e := strconv.ParseInt(raw, 10, 32)
			if e != nil || v < 1 {
				return nil, &releaseError{422, "分页参数无效"}
			}
			*n = v
		}
	}
	source := installHistorySource()
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*)"+source, q.Get("status")).Scan(&total); err != nil {
		return nil, err
	}
	rows, err := projectRows(r.Context(), tx, `SELECT *`+source+` ORDER BY "beginTime" DESC,sort DESC,id LIMIT $2 OFFSET $3`, q.Get("status"), size, (page-1)*size)
	return portalInput{"list": rows, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}, err
}
