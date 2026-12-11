// Package deploy serves the application deployment template API and assembles
// its capability subpackages.
package deploy

import (
	"database/sql"
	"net/http"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/kitting"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/stack"
	"hiops/internal/objectstore"
)

func Register(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string)) {
	RegisterWithProvider(m, db, access, audit, nil)
}

func RegisterWithProvider(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *contract.Provider) {
	RegisterWithStorage(m, db, access, audit, provider, objectstore.ObjectStore{})
}

func RegisterWithStorage(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *contract.Provider, store objectstore.ObjectStore, key ...string) {
	sources := contract.StorageSources{Objects: store}
	if len(key) > 0 {
		sources.CredentialKey = key[0]
	}
	RegisterWithStorageSources(m, db, access, audit, provider, sources)
}

func RegisterWithStorageSources(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *contract.Provider, sources contract.StorageSources) {
	base := contract.NewService(db, audit, provider, sources)
	mdl := model.New(base)
	mdl.RegisterModels(m, access)
	mdl.RegisterVersionedModels(m, access)
	mdl.RegisterComponentTemplates(m, access)
	mdl.RegisterGroups(m, access)
	grp := group.New(base)
	grp.RegisterGroupExecution(m, access)
	att := attachment.New(base)
	att.RegisterArchives(m, access)
	att.RegisterUploads(m, access)
	stack.New(base).RegisterStacks(m, access)
	grp.RegisterJobs(m, access)
	att.RegisterGroupArchives(m, access)
	kit := kitting.New(base)
	kit.RegisterObjectImports(m, access)
	kit.RegisterKitting(m, access)
	att.RegisterObjectPush(m, access)
	mdl.RegisterConfigQueries(m, access)
	mdl.RegisterResourceQueries(m, access)
}

func IsRead(r *http.Request) bool {
	return contract.IsRead(r)
}
