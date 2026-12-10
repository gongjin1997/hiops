package objectstore

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
)

// ListBuckets returns the bucket names available to the configured storage account.
func (o ObjectStore) ListBuckets(ctx context.Context) ([]string, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeBuckets(ctx)
	}
	resp, err := o.sendResource(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("bucket listing failed")
	}
	var data struct {
		XMLName xml.Name `xml:"ListAllMyBucketsResult"`
		Buckets *struct {
			Items []struct{ Name string } `xml:"Bucket"`
		} `xml:"Buckets"`
	}
	if err = xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&data); err != nil {
		return nil, err
	}
	if data.Buckets == nil {
		return nil, errors.New("incomplete bucket listing")
	}
	names := make([]string, 0, len(data.Buckets.Items))
	for _, bucket := range data.Buckets.Items {
		if bucket.Name == "" {
			return nil, errors.New("bucket name missing")
		}
		names = append(names, bucket.Name)
	}
	return names, nil
}
