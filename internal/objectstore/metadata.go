package objectstore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

// ObjectExists distinguishes a missing artifact from an unavailable repository.
func (o ObjectStore) ObjectExists(ctx context.Context, bucket, key string) (bool, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeExists(ctx, bucket, key)
	}
	resp, e := o.send(ctx, http.MethodHead, bucket, key)
	if e != nil {
		return false, e
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, errors.New("制品存储未能核对文件")
	}
}

// PutStream preserves the known length when forwarding a stored artifact. A
// rejected or truncated transfer must not produce a successful item receipt.
func (o ObjectStore) PutStream(ctx context.Context, bucket, key string, body io.Reader, size int64) error {
	return o.PutStreamWithMetadata(ctx, bucket, key, body, size, nil)
}

// PutStreamWithMetadata includes supplied user metadata in the object storage Signature V2 request.
func (o ObjectStore) PutStreamWithMetadata(ctx context.Context, bucket, key string, body io.Reader, size int64, metadata map[string]string) error {
	o = o.Resolve(ctx)
	if o.IsNative() {
		if len(metadata) != 0 {
			return ErrNativeMetadataUnsupported
		}
		return o.nativePut(ctx, bucket, key, body, size)
	}
	if bucket == "" {
		bucket = o.DefaultBucket
	}
	if bucket == "" || strings.ContainsAny(bucket, "/\\") || bucket == "." || bucket == ".." || key == "" {
		return ErrStoreConfiguration
	}
	res, err := o.sendSizedBody(ctx, http.MethodPut, "/"+bucket+"/"+key, nil, body, "application/octet-stream", size, metadata)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("目标制品库未确认写入")
	}
	return nil
}
