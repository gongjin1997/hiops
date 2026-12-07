package webui

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// ZIP entries know their size before inflation. HTTP can evaluate validators,
// HEAD and ranges using that metadata. Open the compressed data only on Read.
type archiveContent struct {
	file             *zip.File
	source           io.ReadCloser
	position, readAt int64
}

func (c *archiveContent) Seek(offset int64, origin int) (int64, error) {
	switch origin {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += c.position
	case io.SeekEnd:
		offset += int64(c.file.UncompressedSize64)
	default:
		return c.position, errors.New("无效的文件偏移")
	}
	if offset < 0 {
		return c.position, errors.New("无效的文件偏移")
	}
	c.position = offset
	return offset, nil
}
func (c *archiveContent) Read(buf []byte) (int, error) {
	if c.position >= int64(c.file.UncompressedSize64) {
		return 0, io.EOF
	}
	if c.source == nil || c.position < c.readAt {
		if c.source != nil {
			c.source.Close()
		}
		reader, err := c.file.Open()
		if err != nil {
			c.source = nil
			return 0, err
		}
		c.source = reader
		c.readAt = 0
	}
	if skip := c.position - c.readAt; skip > 0 {
		n, err := io.CopyN(io.Discard, c.source, skip)
		c.readAt += n
		if err != nil {
			return 0, err
		}
	}
	n, err := c.source.Read(buf)
	c.position += int64(n)
	c.readAt += int64(n)
	return n, err
}
func (c *archiveContent) Close() {
	if c.source != nil {
		c.source.Close()
	}
}

type preparedAsset struct {
	once         sync.Once
	prepare      func([]byte) ([]byte, error)
	data         []byte
	etag, policy string
	err          error
}

func adaptAsset(edit func([]byte) []byte) func([]byte) ([]byte, error) {
	return func(data []byte) ([]byte, error) { return edit(data), nil }
}
func publishedAdapter(name string) func([]byte) ([]byte, error) {
	switch name {
	case "/roma-web-common/header/js/romaBasic.js", "/liveops/common/header/js/romaBasic.js":
		return func([]byte) ([]byte, error) { return files.ReadFile("navigation.js") }
	case "/liveops/nodemanage/index.html":
		return roleControlPage
	case "/liveops/nodemanage/p__nodemanage__agent.da7e5f28.async.js":
		return roleControlColumn("agent")
	case "/liveops/nodemanage/p__nodemanage__master.ca37de8d.async.js":
		return roleControlColumn("master")
	case "/liveops/nodemanage/p__nodemanage__router.0b486261.async.js":
		return roleControlColumn("router")
	case "/liveops/systemcfg/index.html":
		return settingsEntry
	case "/liveops/systemcfg/p__systemcfg__saltManage.f321f423.async.js":
		return saltMinionEntry
	case "/liveops/deployDelivers/p__deployDelivers__systemcfg__serviceConfig.41015de4.async.js":
		return adaptAsset(deliveryPicker)
	case "/liveops/deployDelivers/p__deployDelivers__homePage.6577751d.async.js":
		return adaptAsset(deliveryHomeChart)
	case "/liveops/appdeploy/vendors.c36e6c8a.async.js":
		return adaptAsset(ecrScopeLabels)
	case "/liveops/appdeploy/p__roma__resourceInit.02ada26a.async.js":
		return adaptAsset(resourceInitEntry)
	case "/liveops/cmdb/vendors.b8d001bc.async.js":
		return cmdbEnrollmentEntry
	case "/liveops/cmdb/p__cmonitor__dynamicGroup__index.95b7b6a0.async.js":
		return adaptAsset(dynamicGroupEntry)
	case "/liveops/systemcfg/p__systemcfg__column__addColumn.75b775a5.async.js":
		return adaptAsset(columnVisibility)
	case "/liveops/p__liveapp__platform.10a124d8.async.js":
		return adaptAsset(portalNavigation)
	case "/liveops/p__liveapp__sendFile.45206d6f.async.js":
		return foundationRiskEntry("sendFile")
	case "/liveops/p__liveapp__order.fbbeec91.async.js":
		return foundationRiskEntry("order")
	case "/liveops/p__liveapp__downloadFile.c9cda1f8.async.js":
		return foundationRiskEntry("downloadFile")
	}
	if strings.HasPrefix(path.Base(name), "umi.") && path.Ext(name) == ".js" {
		return adaptAsset(nativeBusinessEntry)
	}
	if path.Ext(name) == ".html" {
		return func(b []byte) ([]byte, error) { return b, nil }
	}
	return nil
}
func (p *preparedAsset) serve(w http.ResponseWriter, r *http.Request, name string, file *zip.File) {
	p.once.Do(func() {
		rd, err := file.Open()
		if err != nil {
			p.err = err
			return
		}
		defer rd.Close()
		raw, err := io.ReadAll(rd)
		if err != nil {
			p.err = err
			return
		}
		p.data, p.err = p.prepare(raw)
		if p.err != nil {
			return
		}
		if path.Ext(name) == ".html" {
			if path.Base(name) == "index.html" {
				p.data = publishedViewport.ReplaceAllLiteral(p.data, []byte(scalableViewport))
			}
			p.policy = pagePolicy(p.data)
		} else {
			p.etag = fmt.Sprintf(`"%x"`, sha256.Sum256(p.data))
		}
	})
	if p.err != nil {
		http.Error(w, "页面资源读取失败", 500)
		return
	}
	data := p.data
	if p.policy != "" {
		w.Header().Set("Content-Security-Policy", p.policy)
		w.Header().Set("Cache-Control", "no-store")
		if id := r.PathValue("viewEnvironment"); id != "" {
			// The cached HTML and its policy are shared; the selected environment belongs only to this response.
			tag := `<head><script src="/liveops/page-environment.js" data-environment="` + html.EscapeString(id) + `"></script>`
			data = bytes.Replace(data, []byte("<head>"), []byte(tag), 1)
		}
	} else {
		w.Header().Set("ETag", p.etag)
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(data))
}
