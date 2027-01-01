package version

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/httpx"
)

// Collect only declared parameter names. Shell variables may be braced,
// Python also looks up keys in quoted strings. Keep at most one unfinished
// token so a block edge never turns $PORT_NAME into a reference to $PORT.
type scriptParams struct {
	names map[string]bool
	found map[string]bool // true for a shell-style reference in either language
	tail  []byte
}

func newScriptParams(params []ParamDefinition) *scriptParams {
	p := &scriptParams{names: map[string]bool{}, found: map[string]bool{}}
	for _, d := range params {
		p.names[d.Key] = true
	}
	return p
}

func (p *scriptParams) Write(data []byte) (int, error) {
	const overlap = 64 + 3 // longest allowed name, braces and dollar
	if len(p.names) == 0 {
		return len(data), nil
	}
	prefix := append(p.tail, data[:min(len(data), overlap)]...)
	if len(data) <= overlap {
		p.scan(prefix, false)
		p.tail = prefix[max(0, len(prefix)-overlap):]
	} else {
		if len(p.tail) > 0 {
			p.scan(prefix, false)
		}
		p.scan(data, false)
		p.tail = bytes.Clone(data[len(data)-overlap:])
	}
	return len(data), nil
}

func (p *scriptParams) scan(data []byte, final bool) {
	for {
		i := bytes.IndexAny(data, "$'\"")
		if i < 0 {
			return
		}
		marker := data[i]
		data = data[i+1:]
		key := data
		brace := marker == '$' && len(key) > 0 && key[0] == '{'
		if brace {
			key = key[1:]
		}
		n := 0
		for n < len(key) && n <= 64 && isParamIdentChar(key[n]) {
			n++
		}
		if n == 0 || n > 64 || !p.names[string(key[:n])] {
			continue
		}
		if brace {
			if n == len(key) || !strings.ContainsRune("}:-+=?#%/", rune(key[n])) {
				continue
			}
		} else if marker != '$' {
			if n == len(key) || key[n] != marker {
				continue
			}
		} else if n == len(key) && !final {
			continue
		}
		name := string(key[:n])
		p.found[name] = p.found[name] || marker == '$'
	}
}

func (p *scriptParams) used(kind string) []string {
	p.scan(p.tail, true)
	var keys []string
	for k, shell := range p.found {
		if shell || agentproto.CanonicalScriptType(kind) == "python" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func (sc ScriptEntry) uses(key string) bool {
	_, found := slices.BinarySearch(sc.referenced, key)
	return found
}

// Stage a shared install script once for the entire release. A script embedded
// in a template uses the same storage path and is removed from the template.
func (m *ManifestV2) stageScripts(ctx context.Context, root *os.Root, batch *artifact.Batch) error {
	type input struct {
		file   artifact.File
		params *scriptParams
	}
	staged := map[string]input{}
	for i := range m.Scripts {
		sc := &m.Scripts[i]
		if sc.FileID != "" {
			continue
		}
		item, ok := staged[sc.Path]
		if !ok {
			item.params = newScriptParams(m.Parameters)
			var src io.Reader
			var disk *os.File
			if sc.inline != "" {
				src = strings.NewReader(sc.inline)
			} else {
				f, _, err := (ArtifactEntry{Path: sc.Path}).openSource(root)
				if err != nil {
					return fmt.Errorf("读取版本脚本 %s 失败: %w", sc.Name, err)
				}
				src, disk = f, f
			}
			var err error
			item.file, err = batch.Stage(ctx, io.TeeReader(src, item.params))
			if disk != nil {
				_ = disk.Close()
			}
			if err != nil {
				return err
			}
			if !item.file.Nonblank {
				return httpx.Rejection(fmt.Sprintf("脚本 %s 内容不能为空，且需要不含空字节的 UTF-8 文本", sc.Path))
			}
			staged[sc.Path] = item
		}
		if item.file.SHA256 != sc.SHA256 {
			return httpx.Rejection(fmt.Sprintf("脚本 %s SHA-256 校验失败（期望 %s，实际 %s）", sc.Name, sc.SHA256, item.file.SHA256))
		}
		sc.FileID, sc.SizeBytes = item.file.ID, item.file.Size
		sc.referenced = item.params.used(sc.Type)
		sc.inline = ""
	}
	return nil
}
