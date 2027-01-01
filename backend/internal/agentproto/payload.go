package agentproto

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
)

// MaxArtifactBytes 是发布和产品交付共用的单个流式制品上限。
const MaxArtifactBytes int64 = 10 << 30

// PayloadReader 在每个块之间检查取消，本地制品和网络流都用同一规则。
func PayloadReader(ctx context.Context, src io.Reader) io.Reader {
	return payloadReader{ctx, src}
}

type payloadReader struct {
	ctx    context.Context
	source io.Reader
}

func (r payloadReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

// CopyPayload 最多多读一个字节以检测源文件变化。调用者核对长度和摘要后才能发布。
func CopyPayload(ctx context.Context, dst io.Writer, src io.Reader, size int64, buf []byte) (int64, string, error) {
	hash := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(dst, hash), io.LimitReader(PayloadReader(ctx, src), size+1), buf)
	if err == nil {
		err = ctx.Err()
	}
	return n, hex.EncodeToString(hash.Sum(nil)), err
}
