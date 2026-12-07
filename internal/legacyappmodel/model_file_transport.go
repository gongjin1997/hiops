package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/lib/pq"

	"liveops/internal/legacytransfer"
	"liveops/internal/nodeoperation"
)

const ModelFileTransportPrefix = "model-file-"

type ModelFileOrder struct {
	IACFileHandoff
	StackConfig                                                      *StackConfigOrigin `json:"stackConfig,omitempty"`
	Action, ModelJob, ModelTask, Registration, Binding, RiskApproval string
	Deadline                                                         time.Time
	Dictionary, Global, ProtectedDefaults                            bool
}

type ModelFileReceipt struct {
	SHA256, Target, User, Mode string
	OwnerPrimaryGroup          bool
}

type ModelFileObservation struct {
	State   string
	Receipt *ModelFileReceipt
}

type ModelFileTransport struct {
	Bind    func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]IACNode, error)
	Queue   func(context.Context, *sql.Tx, ModelFileOrder) (map[string]string, error)
	Observe func(context.Context, *sql.Tx, ModelFileOrder, map[string]string) (map[string]ModelFileObservation, error)
	Cancel  func(context.Context, *sql.Tx, ModelFileOrder) error
	Approve func(*http.Request, *sql.Tx, string, string, string) (string, error)
}

// StageVerifiedIACFile writes to a transaction-local temporary table. Callers
// hold no application or authorization locks while opening and reading the source.
func StageVerifiedIACFile(ctx context.Context, tx *sql.Tx, source io.Reader, length int64, digest string) error {
	hash := sha256.New()
	if err := legacytransfer.StageStream(ctx, tx, io.TeeReader(source, hash), length); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var pgError *pq.Error
		if errors.As(err, &pgError) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone) {
			return err
		}
		return modelError("文件来源中断、超出容量或长度不符")
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return modelError("文件实际内容与登记摘要不符")
	}
	return nil
}

func (rules IACFileRegistry) AdmitsModelFile(order ModelFileOrder) bool {
	rule, ok := rules[order.Registration]
	if !ok || rule.Environment != order.Environment || rule.App != order.App || rule.fingerprint() != order.Binding ||
		rule.User != order.User || rule.Mode != fmt.Sprintf("%04o", order.Mode) {
		return false
	}
	if origin := order.StackConfig; origin != nil {
		digest, err := hex.DecodeString(order.SHA256)
		return rule.Source == stackConfigSource && origin.ConfigID == rule.Reference && rule.Destination == order.Target &&
			err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == order.SHA256 && (rule.SHA256 == "" || rule.SHA256 == order.SHA256)
	}
	return rule.Source != stackConfigSource && rule.modelTarget() == order.Target && rule.SHA256 == order.SHA256
}

// MatchIACFileReceipt verifies the registered file properties against the
// node's receipt. It is shared by the original IaC and model transport paths.
func MatchIACFileReceipt(out nodeoperation.Result, target, user, digest, mode string) *ModelFileReceipt {
	if !out.Success || !out.OwnerPrimaryGroup || out.SHA256 != digest || out.Message != target ||
		out.FileUser != user || out.FileMode != mode || out.IACScript != nil || out.StackStatus != nil {
		return nil
	}
	return &ModelFileReceipt{SHA256: digest, Target: target, User: user, Mode: mode, OwnerPrimaryGroup: true}
}
