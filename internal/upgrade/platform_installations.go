package upgrade

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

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

func (s *Service) RecordInstallDigestForTest(ctx context.Context, digest string) error {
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
