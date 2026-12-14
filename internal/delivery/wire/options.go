package wire

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/objectstore"
)

// ObjectStoreCacheSubdir is the platform-managed subdirectory under the
// configured staging data root for object-store local cache metadata (D26).
const ObjectStoreCacheSubdir = "object-store-cache"

// ObjectStoreCacheRootFromStageDir derives the per-instance object-store cache
// root directory from software.stage_dir. Empty input is pinned immediately to
// the same per-user default temp root used by internal/software rather than
// deferring to mutable process-global staging state. Invalid inputs (relative
// paths, control characters, or paths that clean to filesystem root "/") are
// returned without appending ObjectStoreCacheSubdir so registration validation
// rejects them explicitly.
func ObjectStoreCacheRootFromStageDir(stageDir string) string {
	dir := strings.TrimSpace(stageDir)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "hiops-downloads-"+strconv.Itoa(os.Geteuid()))
	}
	if strings.ContainsAny(dir, "\x00\r\n") || !filepath.IsAbs(dir) {
		return dir
	}
	cleaned := filepath.Clean(dir)
	if cleaned == string(filepath.Separator) || filepath.Dir(cleaned) == cleaned {
		return cleaned
	}
	return filepath.Join(cleaned, ObjectStoreCacheSubdir)
}

type DeliveryStorageSettings struct {
	SourceBucket         string
	TemplateTargetDir    string
	TemplateTargetBucket string
	ParameterSourceID    string
	ImportPathKeyword    string
	ImportDayCount       int
}

type Options struct {
	ProjectID                        string
	ImportPathKeyword                string
	ImportDayCount                   int
	CredentialKey                    string
	Storage                          objectstore.ObjectStore
	OpenLibraryRead                  func(http.ResponseWriter, *http.Request, bool) (*sql.Tx, bool)
	VersionSourceDir                 string
	VersionSourceBucket              string
	ObjectStoreCacheRoot             string
	PrecheckMaxAge                   time.Duration
	ParameterImport                  ParameterImportScope
	ParameterImportSourceID          string // Optional deployment-provided source identity or revision.
	AuthorizeKittingPublish          func(*http.Request, *sql.Tx) (bool, error)
	KittingRegistryURL               string
	KittingRegistryNamespace         string
	KittingRegistryAuth              string
	KittingRegistryCACertPEM         string
	KittingRegistryAllowInsecureHTTP bool
	ResolveRegistry                  func(context.Context, *sql.Tx) (EnvironmentRegistry, error)
	ResolveDeliveryStorage           func(context.Context, *sql.Tx) (DeliveryStorageSettings, bool)
	TemplateTargetDir                string
	TemplateTargetBucket             string
}

// Resolved returns a copy of Options with live DB-backed object storage and
// delivery storage overrides applied (P4-13).
func (o Options) Resolved(ctx context.Context) Options {
	return o.ResolvedTx(ctx, nil)
}

// ResolvedTx applies live DB-backed object storage and delivery storage overrides
// using tx when running inside an open transaction (avoiding extra pool connections).
func (o Options) ResolvedTx(ctx context.Context, tx *sql.Tx) Options {
	wasNative := o.Storage.IsNative()
	if tx != nil {
		o.Storage = o.Storage.WithTx(tx)
	}
	o.Storage = o.Storage.Resolve(ctx)
	if wasNative && !o.Storage.IsNative() && (o.VersionSourceBucket == "" || o.VersionSourceBucket == objectstore.NativeBucket) {
		o.VersionSourceBucket = o.Storage.DefaultBucket
	}
	if o.ResolveDeliveryStorage != nil {
		if ds, ok := o.ResolveDeliveryStorage(ctx, tx); ok {
			if ds.SourceBucket != "" {
				o.VersionSourceBucket = ds.SourceBucket
			}
			if ds.TemplateTargetDir != "" {
				o.TemplateTargetDir = ds.TemplateTargetDir
			}
			if ds.TemplateTargetBucket != "" {
				o.TemplateTargetBucket = ds.TemplateTargetBucket
			}
			if ds.ParameterSourceID != "" {
				o.ParameterImportSourceID = ParameterImportSourceID(o.VersionSourceDir, ds.ParameterSourceID)
			}
			if ds.ImportPathKeyword != "" {
				o.ImportPathKeyword = ds.ImportPathKeyword
			}
			if ds.ImportDayCount > 0 {
				o.ImportDayCount = ds.ImportDayCount
			}
		}
	}
	return o
}

// ParameterImportScope is set by the environment's authenticated dispatcher.
// Authorize rechecks the original admission action. When stable is true the
// authorization must stay valid for the remainder of the transaction.
type ParameterImportScope struct {
	Environment, Application string
	Authorize                func(ctx context.Context, tx *sql.Tx, actor string, stable bool) (bool, error)
}

func (s ParameterImportScope) Bound() bool {
	return s.Environment != "" && s.Application != "" && s.Authorize != nil
}

// ParameterImportSourceID binds queued reads to the configured source across
// restarts. Two host directories can be mounted at exactly the same container path.
func ParameterImportSourceID(dir, registered string) string {
	if registered != "" {
		return "registered:" + registered
	}
	if dir == "" {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "directory:unavailable"
	}
	return ParameterDirectoryID(info)
}

func ParameterDirectoryID(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return "directory:" + strconv.FormatUint(uint64(stat.Dev), 10) + ":" + strconv.FormatUint(stat.Ino, 10)
}

// RegistryTarget identifies the endpoint and namespace covered by a registration.
type RegistryTarget struct {
	URL, Namespace string
}

// EnvironmentRegistry carries the public default and a lazy, scope-checked
// credential lookup. Parse and queue operations can use it without secrets.
type EnvironmentRegistry struct {
	Target            RegistryTarget
	CACertPEM         string
	AllowInsecureHTTP bool
	Credentials       func(RegistryTarget) (string, error)
}

func (r EnvironmentRegistry) RuleValues() Object {
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(r.Target.URL, "https://"), "http://"), "/")
	return Object{"imageRepo": host, "imageOrga": r.Target.Namespace}
}

func (o Options) EnvironmentRegistry(ctx context.Context, tx *sql.Tx) (EnvironmentRegistry, error) {
	if o.ResolveRegistry != nil {
		return o.ResolveRegistry(ctx, tx)
	}
	return EnvironmentRegistry{
		Target:            RegistryTarget{URL: o.KittingRegistryURL, Namespace: o.KittingRegistryNamespace},
		CACertPEM:         o.KittingRegistryCACertPEM,
		AllowInsecureHTTP: o.KittingRegistryAllowInsecureHTTP,
		Credentials:       func(RegistryTarget) (string, error) { return o.KittingRegistryAuth, nil },
	}, nil
}

func PinKittingRegistry(meta Object, target RegistryTarget) {
	if target.URL != "" && target.Namespace != "" {
		meta["registryURL"], meta["registryNamespace"] = target.URL, target.Namespace
	}
}
