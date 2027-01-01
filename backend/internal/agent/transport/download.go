package transport

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"time"
)

var (
	ErrDownloadDigest = errors.New("下载文件与源快照的摘要不符")
	ErrDownloadLength = errors.New("下载文件长度或续传范围与源快照不符")
)

// Download appends only authenticated, contiguous ranges to a private staging
// file. A lost response resumes at the first unwritten byte, with the original
// digest state. A caller must publish the file only after this method succeeds.
// A companion archive can omit its size (-1), but always supplies SHA-512.
func (c *Client) Download(ctx context.Context, path, lease string, dst io.Writer, size int64, expect string) error {
	var digest hash.Hash
	switch len(expect) {
	case 64:
		digest = sha256.New()
	case 128:
		digest = sha512.New()
	default:
		return ErrDownloadDigest
	}
	if _, err := hex.DecodeString(expect); err != nil {
		return ErrDownloadDigest
	}
	if size < -1 {
		return ErrDownloadLength
	}
	d := transfer{dst: io.MultiWriter(dst, digest), total: size, buf: make([]byte, 128<<10)}
	for failures := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := d.offset
		retry, err := d.read(ctx, c, path, lease)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			break
		}
		if !retry {
			return err
		}
		if d.offset > start {
			failures = 0
		} else {
			failures++
		}
		if failures >= 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((100 * time.Millisecond) << failures):
		}
	}
	if d.total >= 0 && d.offset != d.total || size < 0 && d.offset == 0 {
		return ErrDownloadLength
	}
	if hex.EncodeToString(digest.Sum(nil)) != expect {
		return ErrDownloadDigest
	}
	return nil
}

type transfer struct {
	dst           io.Writer
	total, offset int64
	buf           []byte
}

// Only an idle read expires. A slow stream that keeps making progress follows
// the caller's job lease and cancellation, with no transfer-wide timeout.
func (d *transfer) read(parent context.Context, c *Client, path, lease string) (bool, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	const idle = 90 * time.Second
	timer := time.AfterFunc(idle, cancel)
	defer timer.Stop()
	headers := http.Header{"Accept-Encoding": {"identity"}}
	if d.offset > 0 {
		headers.Set("Range", fmt.Sprintf("bytes=%d-", d.offset))
	}
	res, err := c.RequestHeaders(ctx, http.MethodGet, path, lease, nil, headers)
	if err != nil {
		var resp *ResponseError
		if !errors.As(err, &resp) {
			return true, err
		}
		if resp.reason == "ARTIFACT_INTEGRITY" {
			return false, ErrDownloadDigest
		}
		return resp.Temporary(), err
	}
	defer res.Body.Close()
	if d.offset == 0 {
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Range") != "" {
			return false, ErrDownloadLength
		}
		if d.total < 0 {
			d.total = res.ContentLength
		}
	} else {
		if d.total < 0 || res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", d.offset, d.total-1, d.total) {
			return false, ErrDownloadLength
		}
	}
	if res.ContentLength >= 0 && res.ContentLength != d.total-d.offset {
		return false, ErrDownloadLength
	}
	for {
		timer.Reset(idle)
		n, readErr := res.Body.Read(d.buf)
		if err := ctx.Err(); err != nil {
			return true, err
		}
		if n > 0 {
			if d.total >= 0 && int64(n) > d.total-d.offset {
				return false, ErrDownloadLength
			}
			written, err := d.dst.Write(d.buf[:n])
			if err != nil {
				return false, err
			}
			if written != n {
				return false, io.ErrShortWrite
			}
			d.offset += int64(n)
		}
		if readErr == io.EOF && (d.total < 0 || d.offset == d.total) {
			return false, nil
		}
		if readErr != nil || n == 0 {
			if readErr == nil || readErr == io.EOF {
				readErr = io.ErrUnexpectedEOF
			}
			return d.offset == 0 || d.total > d.offset, readErr
		}
	}
}
