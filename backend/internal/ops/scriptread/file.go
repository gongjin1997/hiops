package scriptread

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/artifact"
	"hiops/internal/exec"
)

type File struct {
	ID, Scope, Digest string
	Size              int64
}

func (f File) Open(ctx context.Context, q artifact.Queryer, key string) (*artifact.Reader, error) {
	src, err := artifact.Open(ctx, q, key, f.Scope, f.ID)
	if err != nil {
		return nil, err
	}
	if !src.Nonblank || src.Size != f.Size || src.SHA256 != f.Digest {
		return nil, ErrContentChanged
	}
	return src, nil
}

// Rule expressions can span blocks, so match a verified, seekable private
// snapshot. With no configured rules the metadata check suffices here.
func (f File) Check(ctx context.Context, tx *sql.Tx, key string, rules exec.ScriptRules) error {
	if rules.Empty() {
		return nil
	}
	src, err := f.Open(ctx, tx, key)
	if errors.Is(err, ErrContentChanged) {
		return err
	}
	if err != nil {
		return errors.New("暂时无法读取脚本文件，请检查制品存储")
	}
	snapshot, err := src.Snapshot()
	if err != nil {
		return errors.New("无法校验脚本文件，请检查制品存储和暂存空间")
	}
	defer snapshot.Close()
	_, err = rules.Check(ctx, snapshot.Reader)
	return err
}
