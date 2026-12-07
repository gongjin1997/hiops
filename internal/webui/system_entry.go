package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
)

var styleHref = regexp.MustCompile(`(?i)<link\b[^>]*\bhref="([^"]+\.css)"[^>]*>`)
var scriptSrc = regexp.MustCompile(`(?i)<script\b[^>]*\bsrc="([^"]+)"[^>]*>\s*</script>`)

// Select one frontend before either router starts. Hash routes and the browser's
// back button keep working across the published settings pages and native admin.
func settingsEntry(original []byte) ([]byte, error) {
	compiled, err := files.ReadFile("dist/index.html")
	if err != nil {
		return nil, err
	}
	oldCSS := styleHref.FindSubmatch(original)
	newCSS := styleHref.FindSubmatch(compiled)
	js := scriptSrc.FindSubmatch(compiled)
	oldJS := scriptSrc.FindAllSubmatch(original, -1)
	if len(oldCSS) != 2 || len(newCSS) != 2 || len(js) != 2 || len(oldJS) == 0 {
		return nil, fmt.Errorf("系统管理入口资源缺失")
	}
	sources := make([]string, 0, len(oldJS))
	for _, v := range oldJS {
		sources = append(sources, string(v[1]))
	}
	paths, _ := json.Marshal(sources)
	element := fmt.Sprintf(`<script src="/liveops/settings-entry.js" data-native-js="%s" data-native-css="%s" data-module-css="%s" data-module-js="%s" defer></script>`,
		html.EscapeString(string(js[1])), html.EscapeString(string(newCSS[1])), html.EscapeString(string(oldCSS[1])), html.EscapeString(string(paths)))
	clean := styleHref.ReplaceAll(original, nil)
	clean = scriptSrc.ReplaceAll(clean, nil)
	return bytes.Replace(clean, []byte("</body>"), []byte(element+"</body>"), 1), nil
}

// Replace the release's static sample announcements and numbered carousel with
// the live menu directory. React owns the mount point, the shared header owns
// its permission-filtered menu response. Both can load in either order.
func portalNavigation(data []byte) []byte {
	start := bytes.Index(data, []byte(`},ke=(a("fV52"),a("3I+P"))`))
	end := bytes.Index(data, []byte(`,Te=r["a"].Content`))
	if start < 0 || end <= start {
		return data
	}
	var out bytes.Buffer
	out.Write(data[:start])
	out.WriteString(`},Pe=function(){return o.a.createElement("aside",{className:$.a["platform-content-right"]},o.a.createElement("liveops-directory",null))}`)
	out.Write(data[end:])
	// The header and directory now share one catalog. Do not mount the duplicate
	// portal-only rail: it made a second menu request and opened a different tab.
	return bytes.Replace(out.Bytes(), []byte(`o.a.createElement(te,null),o.a.createElement(Te,`), []byte(`o.a.createElement(Te,`), 1)
}

// Keep the released request client and replace the column form's own read.
// Other chunks can register the same cached permission module before this page.
func columnVisibility(data []byte) []byte {
	data = bytes.Replace(data, []byte(`jn=n("zprr"),kn=n(`),
		[]byte(`jn=n("zprr"),readMenuOptions=n("t3Un")["a"],kn=n(`), 1)
	return bytes.Replace(data,
		[]byte(`Object(jn["s"])({})`),
		[]byte(`readMenuOptions("/liveops/system/api/menu/visibility-options")`), 1)
}
