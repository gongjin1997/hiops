package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type DatabaseChoice struct {
	Name       string `json:"name" required:"true" label:"产品连接名称"`
	Connection string `json:"connection" required:"true" label:"现场登记的连接名称"`
	Revision   int64  `json:"revision" required:"true" minimum:"0" label:"选择的修订号"`
}

type DatabasePlan struct {
	DatabaseChoice
	Registered bool `json:"registered" required:"true" label:"本环境已登记"`
}

// A declaration without any consumers applies to every project of the product.
func databaseNames(v *version.SitePlanVersion, scope serviceScope) []string {
	if v == nil || len(v.Connections) == 0 {
		return nil
	}
	needed := make(map[string]bool)
	for _, svc := range v.Services {
		if svc.Connection != "" {
			needed[svc.Connection] = needed[svc.Connection] || scope.includes(svc.Name)
		}
	}
	var names []string
	for _, conn := range v.Connections {
		if yes, bound := needed[conn.Name]; yes || !bound {
			names = append(names, conn.Name)
		}
	}
	return names
}

type PlanBindings struct {
	Services  []ServiceBinding
	databases map[string]DatabaseChoice
}

func (b PlanBindings) database(name string) DatabaseChoice {
	if choice, ok := b.databases[name]; ok {
		return choice
	}
	return DatabaseChoice{Name: name, Connection: name}
}

func (b *PlanBindings) loadDatabases(ctx context.Context, tx *sql.Tx, env, product string) error {
	b.databases = map[string]DatabaseChoice{}
	return store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var d DatabaseChoice
		if err := row.Scan(&d.Name, &d.Connection, &d.Revision); err != nil {
			return err
		}
		b.databases[d.Name] = d
		return nil
	}, `SELECT b.name,c.name,b.revision FROM delivery_site_databases b
 JOIN env_database_connections c ON c.environment_id=b.environment_id AND c.id=b.connection_id
 WHERE b.environment_id=$1 AND b.product=$2`, env, product)
}

func (b PlanBindings) databasePlan(ctx context.Context, tx *sql.Tx, env string, names []string) ([]DatabasePlan, error) {
	if len(names) == 0 {
		return nil, nil
	}
	plan := make([]DatabasePlan, len(names))
	refs := make([]string, len(names))
	for i, name := range names {
		plan[i].DatabaseChoice = b.database(name)
		refs[i] = plan[i].Connection
	}
	available, err := databaseRevisions(ctx, tx, env, refs, false)
	if err != nil {
		return nil, err
	}
	for i, ref := range refs {
		_, plan[i].Registered = available[ref]
	}
	return plan, nil
}

func (p PlanSelection) checkDatabases(v *version.SitePlanVersion, choices []DatabaseChoice, fe *httpx.FieldErrors) {
	if len(choices) == 0 {
		return
	}
	allowed := map[string]bool{}
	for _, name := range databaseNames(v, p.names) {
		allowed[name] = true
	}
	for i, d := range choices {
		field := fmt.Sprintf("databases[%d].", i)
		if !allowed[d.Name] {
			fe.Add(field+"name", "请选择当前版本和工程范围内的数据库用途，每个用途只选一次")
		}
		delete(allowed, d.Name)
		if !dbconn.ValidName(d.Connection) {
			fe.Add(field+"connection", "请选择本环境登记的数据库连接")
		}
		if d.Revision < 0 {
			fe.Add(field+"revision", "请重新读取现场数据库选择")
		}
	}
}

// LockPlanning serializes all site writers. Take shared locks on the selected
// connections in registration order and save all changes in one statement.
func (w *planWrite) writeDatabases(ctx context.Context, tx *sql.Tx, choices []DatabaseChoice) error {
	n := len(choices)
	names, refs, revs := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.Int64Array, n)
	for i, d := range choices {
		names[i], refs[i], revs[i] = d.Name, d.Connection, d.Revision
	}
	registered, err := databaseRevisions(ctx, tx, w.envID, refs, true)
	if err != nil {
		return err
	}
	var fe httpx.FieldErrors
	for i, ref := range refs {
		if c, ok := registered[ref]; ok {
			refs[i] = c.ID
		} else {
			fe.Add(fmt.Sprintf("databases[%d].connection", i), "本环境未登记该数据库连接，请重新选择")
		}
	}
	if fe.Any() {
		return fe.Err()
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO delivery_site_databases(environment_id,product,name,connection_id,updated_by)
 SELECT $1,$2,d.name,d.id,$3 FROM unnest($4::text[],$5::text[],$6::bigint[]) d(name,id,revision)
 LEFT JOIN delivery_site_databases old ON old.environment_id=$1 AND old.product=$2 AND old.name=d.name
 WHERE coalesce(old.revision,0)=d.revision
 ON CONFLICT (environment_id,product,name) DO UPDATE SET connection_id=excluded.connection_id,
 revision=delivery_site_databases.revision+1,updated_by=excluded.updated_by,updated_at=now()`,
		w.envID, w.product, w.actorID, names, refs, revs)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != int64(n) {
		return errBindingChanged
	}
	return nil
}

// Product codes cannot contain a slash. Connection names may contain one.
func DatabaseTargetKey(product, connection string) string {
	return "database:" + product + "/" + connection
}
func DatabaseName(product, key string) (string, error) {
	name, ok := strings.CutPrefix(key, DatabaseTargetKey(product, ""))
	if !ok || product == "" || !dbconn.ValidName(name) {
		return "", errors.New("数据库目标与工程产品不符")
	}
	return name, nil
}
