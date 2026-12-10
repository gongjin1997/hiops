package objectstore

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ListRootPrefixes returns directory prefixes in the bucket's listing order.
// A failed page invalidates the entire result.
func (o ObjectStore) ListRootPrefixes(ctx context.Context, bucket string) ([]string, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeRootPrefixes(ctx, bucket)
	}
	var prefixes []string
	err := o.listDirectoryPages(ctx, bucket, "", func(page rootPage) error {
		prefixes = append(prefixes, page.Prefixes...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return prefixes, nil
}

type DirectoryEntry struct {
	Key      string
	Folder   bool
	Modified time.Time
}

// ListDirectory uses the requested prefix and returns each page's folders before its files.
func (o ObjectStore) ListDirectory(ctx context.Context, bucket, prefix string) ([]DirectoryEntry, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeDirectory(ctx, bucket, prefix)
	}
	var entries []DirectoryEntry
	err := o.listDirectoryPages(ctx, bucket, prefix, func(page rootPage) error {
		for _, key := range page.Prefixes {
			if !directoryChild(key, prefix, true) {
				return errors.New("invalid object listing prefix")
			}
			entries = append(entries, DirectoryEntry{Key: key, Folder: true})
		}
		for _, item := range page.Objects {
			if item.Key == prefix {
				continue
			}
			if !directoryChild(item.Key, prefix, false) {
				return errors.New("invalid object listing key")
			}
			entries = append(entries, DirectoryEntry{Key: item.Key, Modified: item.LastModified})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func directoryChild(key, prefix string, folder bool) bool {
	name, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return false
	}
	if folder {
		name, ok = strings.CutSuffix(name, "/")
	}
	return ok && name != "" && !strings.Contains(name, "/")
}

func (o ObjectStore) listDirectoryPages(ctx context.Context, bucket, prefix string, visit func(rootPage) error) error {
	query := url.Values{"list-type": {"2"}, "delimiter": {"/"}, "fetch-owner": {"false"}}
	if prefix != "" {
		query.Set("prefix", prefix)
	}
	return o.listObjectPages(ctx, bucket, query, visit)
}

// ListCopyPrefix lists the original recursive copy's files without a
// delimiter. It validates each page against its fixed authorized prefix.
func (o ObjectStore) ListCopyPrefix(ctx context.Context, bucket, prefix string) ([]string, error) {
	o = o.Resolve(ctx)
	if o.IsNative() || !validCopyBucket(bucket) || prefix == "" || !strings.HasSuffix(prefix, "/") {
		return nil, ErrStoreConfiguration
	}
	query := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	keys := []string{}
	seen := map[string]bool{}
	err := o.listObjectPages(ctx, bucket, query, func(page rootPage) error {
		for _, item := range page.Objects {
			if !strings.HasPrefix(item.Key, prefix) {
				return errors.New("object listing escaped its registered prefix")
			}
			if strings.HasSuffix(item.Key, "/") {
				continue
			}
			if seen[item.Key] {
				return errors.New("duplicate object in copy listing")
			}
			seen[item.Key] = true
			keys = append(keys, item.Key)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (o ObjectStore) listObjectPages(ctx context.Context, bucket string, query url.Values, visit func(rootPage) error) error {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	for {
		page, err := o.listRootPage(ctx, bucket, query)
		if err != nil {
			return err
		}
		if err := visit(page); err != nil {
			return err
		}
		if !*page.Truncated {
			return nil
		}
		if page.Next == "" || seen[page.Next] {
			return errors.New("invalid object listing continuation")
		}
		seen[page.Next] = true
		query.Set("continuation-token", page.Next)
	}
}

type rootPage struct {
	XMLName   xml.Name `xml:"ListBucketResult"`
	Prefixes  []string `xml:"CommonPrefixes>Prefix"`
	Truncated *bool    `xml:"IsTruncated"`
	Next      string   `xml:"NextContinuationToken"`
	Objects   []struct {
		Key          string
		LastModified time.Time
	} `xml:"Contents"`
}

func (o ObjectStore) listRootPage(ctx context.Context, bucket string, query url.Values) (rootPage, error) {
	var page rootPage
	resp, err := o.sendRequest(ctx, http.MethodGet, bucket, "", query)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return page, errors.New("object listing failed")
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&page); err != nil {
		return page, err
	}
	if page.Truncated == nil {
		return page, errors.New("incomplete object listing")
	}
	return page, nil
}
