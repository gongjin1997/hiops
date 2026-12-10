package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/software"
)

const ModelFileTransportPrefix = contract.ModelFileTransportPrefix

type (
	ModelFileOrder       = contract.ModelFileOrder
	ModelFileReceipt     = contract.ModelFileReceipt
	ModelFileObservation = contract.ModelFileObservation
	ModelFileTransport   = contract.ModelFileTransport
)

// StageVerifiedIACFile writes to a transaction-local temporary table. Callers
// hold no application or authorization locks while opening and reading the source.
func StageVerifiedIACFile(ctx context.Context, tx *sql.Tx, source io.Reader, length int64, digest string) error {
	hash := sha256.New()
	if err := software.StageStream(ctx, tx, io.TeeReader(source, hash), length); err != nil {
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
func MatchIACFileReceipt(out agentproto.OperationResult, target, user, digest, mode string) *ModelFileReceipt {
	return contract.MatchIACFileReceipt(out, target, user, digest, mode)
}
