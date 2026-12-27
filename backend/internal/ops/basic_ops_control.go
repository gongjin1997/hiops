package ops

import (
	"context"
	"database/sql"
	_ "embed"
	"regexp"

	"hiops/internal/exec"
	"hiops/internal/httpx"
)

//go:embed basic_operations.sql
var basicNodeOperationsSchema string

type BasicServer struct {
	HostName string `json:"hostName"`
	Address  string `json:"ip1"`
}

type BasicParameters struct {
	Mode        string                 `json:"mode,omitempty"`
	Group       string                 `json:"group,omitempty"`
	Name        string                 `json:"fileName,omitempty"`
	Destination string                 `json:"destFile,omitempty"`
	Replace     *bool                  `json:"replace,omitempty"`
	Source      string                 `json:"source,omitempty"`
	Package     string                 `json:"packageID,omitempty"`
	Path        string                 `json:"fileUrl,omitempty"`
	ScriptType  string                 `json:"scriptType,omitempty"`
	Script      string                 `json:"script,omitempty"`
	Parameters  []BasicScriptParameter `json:"parameter,omitempty"`
}

type BasicScriptParameter struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"desc,omitempty"`
}

type BasicJobInput struct {
	Name       string          `json:"jobName"`
	Type       string          `json:"taskExeType"`
	Mode       *int            `json:"jobType"`
	Timeout    int             `json:"timeout"`
	Servers    []BasicServer   `json:"serverList"`
	User       string          `json:"executeUser"`
	ApplyType  int             `json:"applyType"`
	Reference  string          `json:"fourName"`
	AgentTag   int             `json:"agentTag"`
	Parameters BasicParameters `json:"jobParameters"`
}

var basicIdentity = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var basicDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func BasicInvalid(message string) error { return &httpx.ReleaseError{Status: 422, Message: message} }

func CheckBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	_, err := basicScriptRuleDigest(ctx, tx, &script)
	return err
}

func basicScriptRuleDigest(ctx context.Context, tx *sql.Tx, script *string) (string, error) {
	rules, err := exec.ReadScriptRules(ctx, tx)
	if err != nil {
		return "", err
	}
	digest, err := rules.Check(script)
	if err != nil {
		return "", BasicInvalid(err.Error())
	}
	return digest, nil
}
