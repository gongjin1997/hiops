package objectstore

import (
	"context"
	"errors"
	"io"
	"net/http"
)

var ErrObjectTooLarge = errors.New("object exceeds configured byte limit")
var ErrObjectNotFound = errors.New("object does not exist")

// GetLimited reads one object and rejects a download larger than maxBytes.
func (o ObjectStore) GetLimited(ctx context.Context, bucket, key string, maxBytes int64) ([]byte, error) {
	o = o.Resolve(ctx)
	if maxBytes < 1 {
		return nil, errors.New("object size limit must be positive")
	}
	if o.IsNative() {
		return o.nativeGet(ctx, bucket, key, maxBytes)
	}
	res, err := o.send(ctx, http.MethodGet, bucket, key)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, ErrObjectNotFound
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("object download failed")
	}
	if res.ContentLength > maxBytes {
		return nil, ErrObjectTooLarge
	}
	reader := &io.LimitedReader{R: res.Body, N: maxBytes}
	value, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if reader.N == 0 {
		var extra [1]byte
		n, err := io.ReadFull(res.Body, extra[:])
		if n != 0 {
			return nil, ErrObjectTooLarge
		}
		if err != io.EOF {
			return nil, err
		}
	}
	return value, nil
}
