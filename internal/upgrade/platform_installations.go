package upgrade

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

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
	AccountEvent     func(context.Context, *sql.Tx, string, string, string) error
	// RunningVersion optionally overrides httpx.RuntimeBuildInfo for evidenced running version lookup.
	RunningVersion func() string
	// RunningDigest optionally overrides the running executable SHA-256 digest lookup.
	RunningDigest func() string
}

const InstallationAPI = httpx.LegacyPrefix + "/model/api/platform"
const InstallationSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `platform_installs(
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,id text NOT NULL UNIQUE,digest text NOT NULL CHECK(length(digest)=64),schema_version integer NOT NULL,
 build_version text NOT NULL,registered timestamptz NOT NULL DEFAULT clock_timestamp(),hidden boolean NOT NULL DEFAULT false);`

// Record the executable that actually bound the HTTP listener and opened the
// migrated database. Repeated starts of the same image do not add entries.
// A return to an earlier image after a different release is a distinct event.
func (s *Service) RecordRunningInstallation(ctx context.Context) error {
	if s != nil && s.RunningDigest != nil {
		if d := s.evidencedRunningDigest(); d != "" {
			return s.RecordInstallDigestWithVersion(ctx, d, s.evidencedRunningVersion())
		}
	}
	digest, err := hashExecutableFile()
	if err != nil {
		return err
	}
	return s.RecordInstallDigestWithVersion(ctx, digest, s.evidencedRunningVersion())
}

func (s *Service) RecordInstallDigest(ctx context.Context, digest string) error {
	productVersion := ""
	if runDigest := s.evidencedRunningDigest(); runDigest != "" && strings.EqualFold(strings.TrimSpace(digest), runDigest) {
		productVersion = s.evidencedRunningVersion()
	}
	return s.RecordInstallDigestWithVersion(ctx, digest, productVersion)
}

// RecordInstallDigestWithVersion records a platform installation event with an optional
// evidenced product version. Repeated starts of the same (digest, schema_version) are
// deduplicated idempotently; returning to an earlier image after a different release
// records a distinct event.
func (s *Service) RecordInstallDigestWithVersion(ctx context.Context, digest, productVersion string) error {
	pv := NormalizeProductVersion(productVersion)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901672)"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH schema_head AS (SELECT max(version) AS version FROM store_schema_versions),
 last_install AS (SELECT digest,schema_version FROM upgrade_platform_installs ORDER BY seq DESC LIMIT 1)
 INSERT INTO upgrade_platform_installs(id,digest,schema_version,build_version)
 SELECT replace(gen_random_uuid()::text,'-',''),$1,version,
  CASE WHEN $2 <> '' THEN format('%s (Go %s+%s)',$2,version,left($1,12))
       ELSE format('Go %s+%s',version,left($1,12)) END
 FROM schema_head
 WHERE NOT EXISTS(SELECT 1 FROM last_install WHERE digest=$1 AND schema_version=version)`, digest, pv)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func hiopsComponent() httpx.PortalInput {
	return httpx.PortalInput{"serviceType": httpx.LegacyUpgradeAppValue, "serviceId": httpx.LegacyUpgradeAppValue, "projectId": httpx.LegacyUpgradeAppValue, "projectName": "Hand Infra OPS Go 服务", "healthyUrl": "/readyz"}
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	s.registerPlatformUpgrade(m)
	for _, op := range []struct{ method, path string }{{"GET", "/serviceList"}, {"GET", "/updateLog"}, {"GET", "/getDeployServiceList/{projectId}"}, {"GET", "/projectLog/{projectId}"}, {"DELETE", "/clear/{projectId}"}} {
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
				data, err = s.installationPage(tx, r)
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
				n, e := hideUnlinkedInstallation(r.Context(), tx, r.PathValue("projectId"))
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
				schemaVer, schemaErr := currentSchemaVersionTx(r.Context(), tx)
				if schemaErr != nil {
					err = schemaErr
					break
				}
				rec, lookupErr := loadVisibleInstallByID(r.Context(), tx, r.PathValue("projectId"), false, schemaVer, s.evidencedRunningVersion(), s.evidencedRunningDigest())
				if errors.Is(lookupErr, sql.ErrNoRows) {
					data, err = platformUpgradeDetail(tx, r, r.PathValue("projectId"), op.path == "/getDeployServiceList/{projectId}")
				} else if lookupErr != nil {
					err = lookupErr
				} else if op.path == "/getDeployServiceList/{projectId}" {
					data = []httpx.PortalInput{hiopsComponent()}
				} else {
					data = httpx.PortalInput{
						"info": rec.toDetailOrLegacyInfo(),
						"logs": rec.installDetailLogs(),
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

func (s *Service) installationPage(tx *sql.Tx, r *http.Request) (httpx.PortalInput, error) {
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
	ctx := r.Context()
	statusFilter := q.Get("status")
	total, err := countUnifiedHistory(ctx, tx, statusFilter)
	if err != nil {
		return nil, err
	}
	schemaVer, err := currentSchemaVersionTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	records, err := queryUnifiedHistory(ctx, tx, statusFilter, size, (page-1)*size, schemaVer, s.evidencedRunningVersion(), s.evidencedRunningDigest())
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		rows = append(rows, rec.toDetailOrLegacyInfo())
	}
	return httpx.PortalInput{"list": rows, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}, nil
}
