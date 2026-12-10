package objectstore

import (
	"context"
	"errors"
	"io"
	"net/http"
)

func (o ObjectStore) OpenObject(ctx context.Context, bucket, key string) (io.ReadCloser, int64, error) {
	body, size, _, err := o.OpenObjectWithETag(ctx, bucket, key)
	return body, size, err
}

// OpenObjectWithETag returns the validator from the same response as the bytes.
func (o ObjectStore) OpenObjectWithETag(ctx context.Context, bucket, key string) (io.ReadCloser, int64, string, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		body, size, err := o.nativeOpen(ctx, bucket, key, NativeMaxSize)
		return body, size, "", err
	}
	res, err := o.send(ctx, http.MethodGet, bucket, key)
	if err != nil {
		return nil, 0, "", err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return nil, 0, "", ErrObjectNotFound
		}
		return nil, 0, "", errors.New("对象下载失败")
	}
	return res.Body, res.ContentLength, strongObjectETag(res.Header.Get("ETag")), nil
}
