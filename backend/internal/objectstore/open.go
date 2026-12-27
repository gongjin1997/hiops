package objectstore

import (
	"context"
	"errors"
	"io"
	"net/http"
)

func (o ObjectStore) OpenObject(ctx context.Context, bucket, key string) (io.ReadCloser, int64, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeOpen(ctx, bucket, key, NativeMaxSize)
	}
	res, err := o.send(ctx, http.MethodGet, bucket, key)
	if err != nil {
		return nil, 0, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return nil, 0, ErrObjectNotFound
		}
		return nil, 0, errors.New("对象下载失败")
	}
	return res.Body, res.ContentLength, nil
}
