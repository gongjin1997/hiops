package modelfile

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"io"

	"github.com/lib/pq"
	"hiops/internal/deploy/contract"
	"hiops/internal/software"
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
		return contract.ModelError("文件来源中断、超出容量或长度不符")
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return contract.ModelError("文件实际内容与登记摘要不符")
	}
	return nil
}
