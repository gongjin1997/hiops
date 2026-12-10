package objectstore

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var ErrObjectCopyUnconfirmed = errors.New("object copy result is unconfirmed")
var ErrObjectCopyRejected = errors.New("object copy was rejected")

// SameRemoteRepository checks that CopyObject can use the same registered
// connection to read and write. Independent credentials require streaming.
func (o ObjectStore) SameRemoteRepository(other ObjectStore) bool {
	v1, e1 := o.effectiveSignatureVersion()
	v2, e2 := other.effectiveSignatureVersion()
	return e1 == nil && e2 == nil && !o.IsNative() && !other.IsNative() && o.Configured() && other.Configured() &&
		o.Endpoint == other.Endpoint && o.AccessKey == other.AccessKey && o.SecretKey == other.SecretKey &&
		v1 == v2 && o.effectiveRegion() == other.effectiveRegion()
}

func (o ObjectStore) CopyObjectAtVersion(ctx context.Context, sourceBucket, sourceKey, targetBucket, targetKey, sourceETag string, target ObjectVersion) error {
	o = o.Resolve(ctx)
	if o.IsNative() || !validCopyBucket(sourceBucket) || !validCopyBucket(targetBucket) ||
		sourceKey == "" || targetKey == "" {
		return ErrStoreConfiguration
	}
	sourceMatch := strongObjectETag(sourceETag)
	match, none := "", "*"
	if target.Exists {
		match, none = strongObjectETag(target.ETag), ""
	}
	if sourceMatch == "" || target.Exists && match == "" {
		return ErrObjectConditionUnsupported
	}
	copySource := (&url.URL{Path: "/" + sourceBucket + "/" + sourceKey}).EscapedPath()
	response, err := o.sendObjectRequest(ctx, http.MethodPut, "/"+targetBucket+"/"+targetKey, nil, nil, "", 0, match, none, copySource, sourceMatch)
	if err != nil {
		return ErrObjectCopyUnconfirmed
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusConflict, http.StatusPreconditionFailed:
		return ErrObjectVersionChanged
	case http.StatusOK:
	default:
		if objectConditionUnsupported(response) || response.StatusCode == http.StatusMethodNotAllowed {
			return ErrObjectConditionUnsupported
		}
		if response.StatusCode >= http.StatusInternalServerError {
			return ErrObjectCopyUnconfirmed
		}
		return ErrObjectCopyRejected
	}

	// The status line can be flushed before S3 completes the copy. Read its
	// entire response and distinguish CopyObjectResult from embedded Error.
	const maxCopyResponse = 64 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, maxCopyResponse+1))
	if err != nil || len(body) > maxCopyResponse {
		return ErrObjectCopyUnconfirmed
	}
	var result struct {
		XMLName xml.Name
		ETag    string
		Code    string
	}
	if err := xml.Unmarshal(body, &result); err != nil {
		return ErrObjectCopyUnconfirmed
	}
	switch result.XMLName.Local {
	case "CopyObjectResult":
		if strongObjectETag(strings.TrimSpace(result.ETag)) != "" {
			return nil
		}
	case "Error":
		switch result.Code {
		case "PreconditionFailed", "ConditionalRequestConflict":
			return ErrObjectVersionChanged
		case "NotImplemented", "UnsupportedHeader", "NotSupported":
			return ErrObjectConditionUnsupported
		default:
			return ErrObjectCopyRejected
		}
	}
	return ErrObjectCopyUnconfirmed
}

func validCopyBucket(bucket string) bool {
	return bucket != "" && bucket != "." && bucket != ".." && !strings.ContainsAny(bucket, "/\\\r\n\x00")
}
