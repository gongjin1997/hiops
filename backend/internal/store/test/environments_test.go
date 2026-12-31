package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestAuthorizeChangeActiveEnvironmentPostgres(t *testing.T) {
	db := testkit.Environment(t)
	testkit.AddAdmin(t, db, "admin")
	testkit.AddUser(t, db, "operator", "main", perm.LevelOperate)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	change := func(tx *sql.Tx, actor string) error {
		return store.AuthorizeChange(ctx, tx, "main", actor, perm.LevelOperate, errors.New("denied"))
	}
	testkit.InTx(t, db, func(tx *sql.Tx) error {
		return errors.Join(change(tx, "admin"), change(tx, "operator"))
	})
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	done := make(chan struct{})
	var result error
	testkit.InTx(t, db, func(removal *sql.Tx) error {
		if err := store.LockReleaseProject(ctx, removal, "main"); err != nil {
			return err
		}
		if _, err := removal.ExecContext(ctx, "UPDATE env_environments SET deleted_at=now() WHERE id='main'"); err != nil {
			return err
		}
		go func() {
			defer close(done)
			result = change(writer, "operator")
		}()
		return testkit.WaitBlockedWriter(ctx, removal, done)
	})
	<-done
	if !errors.Is(result, sql.ErrNoRows) {
		t.Fatalf("waiting operator: %v", result)
	}
	if err := change(writer, "admin"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("admin after deletion: %v", err)
	}
}
