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
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
)

func RetryableTransfer(err error) bool {
	var response *ResponseError
	if errors.As(err, &response) {
		return response.Temporary()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// Do not match bare net.Error on filesystem errors: Go's syscall.Errno implements
	// net.Error (even when Timeout() and Temporary() are both false), which previously
	// misclassified local EACCES/ENOSPC/EROFS stage failures as transient network errors.
	var urlErr *url.Error
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &urlErr) || errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return false
	}
	var network net.Error
	return errors.As(err, &network) && network.Timeout()
}

var (
	ErrDownloadSpace  = errors.New("目标磁盘可用空间不足，清理空间后重试")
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
	if file, ok := dst.(*os.File); ok {
		if err := d.resume(ctx, file, digest); err != nil {
			return err
		}
	}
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
	file          *os.File
}

// Hash the on-disk prefix again. Even a complete checkpoint has to fetch at
// least one byte with this attempt's lease before it can be published.
func (d *transfer) resume(ctx context.Context, file *os.File, digest hash.Hash) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	d.file = file
	d.offset = info.Size()
	if d.total >= 0 && d.offset > d.total {
		return ErrDownloadLength
	}
	if d.offset > 0 && (d.total < 0 || d.offset == d.total) {
		d.offset--
	}
	if err := d.space(); err != nil {
		return err
	}
	if d.offset > 0 {
		r := io.NewSectionReader(file, 0, d.offset)
		n, err := io.CopyBuffer(digest, agentproto.PayloadReader(ctx, r), d.buf)
		if err != nil {
			return err
		}
		if n != d.offset {
			return ErrDownloadLength
		}
	}
	_, err = file.Seek(d.offset, io.SeekStart)
	return err
}

// Block size, free space and quotas belong to the destination filesystem.
// Never infer a maximum from the file size, the agent root or a preset.
func (d *transfer) space() error {
	if d.file == nil || d.total <= d.offset {
		return nil
	}
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(d.file.Fd()), &fs); err != nil {
		return err
	}
	if fs.Blocks > 0 && fs.Bsize > 0 && uint64((d.total-d.offset-1)/int64(fs.Bsize)) >= uint64(fs.Bavail) {
		return ErrDownloadSpace
	}
	return nil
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
		header := res.Header.Get("Content-Range")
		if d.total < 0 {
			_, raw, _ := strings.Cut(header, "/")
			total, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || total <= d.offset {
				return false, ErrDownloadLength
			}
			d.total = total
		}
		if res.StatusCode != http.StatusPartialContent || header != fmt.Sprintf("bytes %d-%d/%d", d.offset, d.total-1, d.total) {
			return false, ErrDownloadLength
		}
	}
	if res.ContentLength >= 0 && res.ContentLength != d.total-d.offset {
		return false, ErrDownloadLength
	}
	if err := d.space(); err != nil {
		return false, err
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
				return false, diskError(err)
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
