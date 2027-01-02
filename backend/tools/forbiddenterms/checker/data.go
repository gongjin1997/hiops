package checker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
)

// DataMatch records the raw rule hit as well as what the matched bytes
// represent. A file can contain both these observations and blocking hits.
type DataMatch struct {
	Hit
	Kind string
}

type span struct {
	start, end int
	kind       string
}

// A canonical SHA-512 SRI digest is exactly 64 bytes. Only the payload of
// an actual resolved package's integrity field is data. Names, URLs, keys
// and all other fields (even on that same line) remain searchable.
var integrityField = regexp.MustCompile(`"integrity"\s*:\s*"sha512-([A-Za-z0-9+/]{86}==)"`)

func integrityRanges(data []byte) []span {
	if !bytes.Contains(data, []byte(`"lockfileVersion"`)) {
		return nil
	}
	var lock struct {
		Version  int `json:"lockfileVersion"`
		Packages map[string]struct {
			Version, Resolved, Integrity string
		}
	}
	if json.Unmarshal(data, &lock) != nil || lock.Version < 2 {
		return nil
	}
	var out []span
	for name, pkg := range lock.Packages {
		if !strings.Contains(name, "node_modules/") || pkg.Version == "" || !strings.HasPrefix(pkg.Resolved, "https://") || !strings.HasPrefix(pkg.Integrity, "sha512-") {
			continue
		}
		payload := strings.TrimPrefix(pkg.Integrity, "sha512-")
		b, err := base64.StdEncoding.Strict().DecodeString(payload)
		if err != nil || len(b) != 64 {
			continue
		}
		// Do not confer data status on a copy in another field.
		if bytes.Count(data, []byte(payload)) != 1 {
			continue
		}
		idx := bytes.Index(data, []byte(payload))
		if idx < 0 {
			continue
		}
		start := bytes.LastIndex(data[:idx], []byte(`"integrity"`))
		if start < 0 {
			continue
		}
		m := integrityField.FindSubmatchIndex(data[start:])
		if m != nil && start+m[2] == idx {
			out = append(out, span{idx, idx + len(payload), "SRI"})
		}
	}
	return out
}

// Binary LR tables use base 46 with a terminating digit and an explicit
// element count. Validate the framing and size of all three adjacent tables,
// including the six integers per parser state. Never classify grammar names.
var parserTables = regexp.MustCompile(`\{version:[1-9][0-9]*,states:"([^"\\]+)",stateData:"([^"\\]+)",goto:"([^"\\]+)",nodeNames:`)

func tableLength(raw []byte) int {
	size, count, value := -1, 0, 0
	for i, ch := range raw {
		if ch < 32 || ch > 126 || ch == '"' || ch == '\\' {
			return -1
		}
		if ch == '~' {
			value = 65535
		} else {
			if ch > '\\' {
				ch--
			}
			if ch > '"' {
				ch--
			}
			digit := int(ch) - 32
			value = value*46 + digit%46
			if (value > len(raw) && size < 0) || uint64(value) > 1<<32-1 {
				return -1
			}
			if digit < 46 {
				if i+1 == len(raw) {
					return -1
				}
				continue
			}
		}
		if size < 0 {
			size = value
		} else {
			count++
		}
		value = 0
	}
	if count != size {
		return -1
	}
	return count
}

func dataRanges(data []byte) []span {
	out := integrityRanges(data)
	if bytes.Contains(data, []byte("stateData:")) {
		for _, m := range parserTables.FindAllSubmatchIndex(data, -1) {
			n := tableLength(data[m[2]:m[3]])
			if n > 0 && n%6 == 0 && tableLength(data[m[4]:m[5]]) > 0 && tableLength(data[m[6]:m[7]]) > 0 {
				for i := 2; i <= 6; i += 2 {
					out = append(out, span{m[i], m[i+1], "LR"})
				}
			}
		}
	}
	return out
}
