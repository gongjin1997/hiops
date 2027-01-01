package configcenter

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type fetchedFile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Content string `json:"content"`
}
type groupFiles struct {
	Environment string        `json:"environment"`
	Group       string        `json:"group"`
	Items       []fetchedFile `json:"items"`
}

// Product clients can read a whole application's current files in one request.
// Pin all revisions in one query and release the connection before streaming.
func (s API) fetchConfigFiles(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Read(w, r)
	if !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "group", "file")
	if !ok {
		return
	}
	group := strings.TrimSpace(q.Get("group"))
	if !httpx.ValidSlug(group) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请提供一个有效的应用标识作为配置分组")
		return
	}
	type row struct {
		id, name, artifactID string
		version              int
	}
	ctx := r.Context()
	items, err := store.Rows(ctx, s.DB, func(src *sql.Rows, v *row) error {
		return src.Scan(&v.id, &v.name, &v.version, &v.artifactID)
	}, `SELECT f.id,f.file_name,r.revision,r.artifact_id`+configRevisions+
		`WHERE f.environment_id=$1 AND r.revision=f.current_version AND f.application=$2 AND ($3='' OR f.file_name=$3) ORDER BY f.file_name`, scope.Env, group, strings.TrimSpace(q.Get("file")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	out := bufio.NewWriterSize(httpx.TransferResponse(w), 64<<10)
	write := func(text string) { _, _ = out.WriteString(text) }
	field := func(value string) { b, _ := json.Marshal(value); _, _ = out.Write(b) }
	write(`{"environment":`)
	field(scope.Env)
	write(`,"group":`)
	field(group)
	write(`,"items":[`)
	for i, v := range items {
		f, err := artifact.Open(ctx, s.DB, s.CredentialKey, scope.Env, v.artifactID)
		if err != nil {
			if i == 0 {
				artifact.RespondError(w, err)
				return
			}
			panic(http.ErrAbortHandler)
		}
		if i != 0 {
			write(",")
		}
		write(`{"id":`)
		field(v.id)
		write(`,"name":`)
		field(v.name)
		write(`,"version":`)
		value, _ := json.Marshal(v.version)
		_, _ = out.Write(value)
		write(`,"content":"`)
		if err = writeEscaped(out, f); err != nil {
			panic(http.ErrAbortHandler)
		}
		write(`"}`)
	}
	write("]}")
	if err := out.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// Escape complete UTF-8 sequences and keep only a partial character across
// reads. A damaged source never becomes a successful, truncated JSON document.
func writeEscaped(out *bufio.Writer, src *artifact.Reader) error {
	buf := make([]byte, 64<<10)
	tail := 0
	for remaining := src.Size; remaining > 0; {
		n, err := io.ReadFull(src, buf[tail:tail+int(min(int64(len(buf)-tail), remaining))])
		if err != nil {
			return err
		}
		remaining -= int64(n)
		n += tail
		end := n
		if remaining != 0 {
			start := n - 1
			for start > 0 && n-start < utf8.UTFMax && !utf8.RuneStart(buf[start]) {
				start--
			}
			if !utf8.FullRune(buf[start:n]) {
				end = start
			}
		}
		if !utf8.Valid(buf[:end]) {
			return artifact.ErrIntegrity
		}
		raw, _ := json.Marshal(string(buf[:end]))
		if _, e := out.Write(raw[1 : len(raw)-1]); e != nil {
			return e
		}
		tail = copy(buf, buf[end:n])
	}
	return nil
}
