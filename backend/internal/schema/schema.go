// Package schema creates the database structure. The scripts under platform
// run once per installation; those under environment run once per environment,
// in a PostgreSQL schema of its own. The scripts are the whole truth: the
// program creates this structure in an empty database and serves no other.
package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// Version numbers the structure for release metadata and the version command.
const Version = 1

//go:embed platform/*.sql environment/*.sql
var files embed.FS

var (
	platform    = read("platform")
	environment = read("environment")
	checksum    = digest(platform + environment)
)

func read(dir string) string {
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		panic(err)
	}
	var b strings.Builder
	for _, entry := range entries {
		raw, err := files.ReadFile(dir + "/" + entry.Name())
		if err != nil {
			panic(err)
		}
		// Comments are for readers: editing one must not turn away a database.
		for line := range strings.Lines(string(raw)) {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				b.WriteString(line)
			}
		}
	}
	return b.String()
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

var (
	ErrEmpty    = errors.New("数据库还没有初始化，请先执行 hiops admin init")
	ErrMismatch = errors.New("数据库结构和这个程序不一致，请换一个空库，或者使用建这个库的程序")
)

// Create builds the platform tables in an empty database. A database that this
// structure already lives in is left alone; any other one is refused untouched.
func Create(ctx context.Context, tx *sql.Tx) error {
	state, err := inspect(ctx, tx)
	if err != nil {
		return err
	}
	switch state {
	case current:
		return nil
	case other:
		return ErrMismatch
	}
	if _, err := tx.ExecContext(ctx, platform); err != nil {
		return fmt.Errorf("建平台表：%w", err)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schema_version(version,checksum) VALUES($1,$2)", Version, checksum)
	return err
}

// CreateEnvironment builds the tables of the environment id, whose row in
// env_environments was just inserted in tx.
func CreateEnvironment(ctx context.Context, tx *sql.Tx, id string) error {
	var base, prior string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema(),current_setting('search_path')").Scan(&base, &prior); err != nil {
		return err
	}
	namespace := store.EnvironmentNamespace(base, id)
	if _, err := tx.ExecContext(ctx, "INSERT INTO env_storages(environment_id,namespace) VALUES($1,$2)", id, namespace); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(namespace)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+pq.QuoteIdentifier(namespace)+",pg_catalog"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, environment); err != nil {
		return fmt.Errorf("建环境表：%w", err)
	}
	_, err := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)", prior)
	return err
}

// Check reports whether db holds exactly the structure this program creates.
func Check(ctx context.Context, db *sql.DB) error {
	state, err := inspect(ctx, db)
	switch {
	case err != nil:
		return err
	case state == empty:
		return ErrEmpty
	case state == other:
		return ErrMismatch
	}
	return nil
}

type state int

const (
	empty state = iota
	current
	other
)

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func inspect(ctx context.Context, db querier) (state, error) {
	var recorded, tables bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('schema_version') IS NOT NULL,
 EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind IN ('r','p'))`).Scan(&recorded, &tables); err != nil {
		return empty, err
	}
	if !recorded {
		if tables {
			return other, nil
		}
		return empty, nil
	}
	var same bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_version WHERE version=$1 AND checksum=$2)", Version, checksum).Scan(&same)
	if err != nil || !same {
		return other, err
	}
	return current, nil
}
