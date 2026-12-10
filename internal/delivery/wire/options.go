package wire

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"

	"hiops/internal/objectstore"
)

type Options struct {
	ProjectID                        string
	ImportPathKeyword                string
	ImportDayCount                   int
	CredentialKey                    string
	Storage                          objectstore.ObjectStore
	OpenLibraryRead                  func(http.ResponseWriter, *http.Request, bool) (*sql.Tx, bool)
	VersionSourceDir                 string
	VersionSourceBucket              string
	ParameterImport                  ParameterImportScope
	ParameterImportSourceID          string // Optional deployment-provided source identity or revision.
	AuthorizeKittingPublish          func(*http.Request, *sql.Tx) (bool, error)
	KittingRegistryURL               string
	KittingRegistryNamespace         string
	KittingRegistryAuth              string
	KittingRegistryCACertPEM         string
	KittingRegistryAllowInsecureHTTP bool
	ResolveRegistry                  func(context.Context, *sql.Tx) (EnvironmentRegistry, error)
	TemplateTargetDir                string
	TemplateTargetBucket             string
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
