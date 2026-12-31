package ops

import (
	"context"
	"database/sql"
	"regexp"

	"hiops/internal/exec"
	"hiops/internal/httpx"
)

var basicIdentity = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var basicDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func BasicInvalid(message string) error { return &httpx.ReleaseError{Status: 422, Message: message} }

func CheckBasicScriptRules(ctx context.Context, tx *sql.Tx, env, script string) error {
	rules, err := exec.ReadScriptRules(ctx, tx, env)
	if err != nil {
		return err
	}
	_, err = rules.Check(&script)
	if err != nil {
		return BasicInvalid(err.Error())
	}
	return nil
}
