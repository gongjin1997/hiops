package artifact_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestSoftwareDescriptorResumePostgres(t *testing.T) {
	s := artifact.Store{DB: testkit.Environment(t)}
	ctx := t.Context()
	const n = artifact.BlockBytes
	const first = `{"kind": "elastics\u0`
	hash := strings.Repeat("a", 128)
	raw := []byte(strings.Repeat(" ", n-len(first)) + first + `065arch","sha512":` + strings.Repeat("\n\t", n/2) + fmt.Sprintf(`"%s","version":"8.19.0"}`, hash))
	sum := store.SHA256Hex(raw)
	for i := 0; i < len(raw); i += n {
		next, err := s.Begin(ctx, owner, int64(len(raw)), sum)
		if err != nil || next.Size != int64(i) {
			t.Fatal(next.Size, err)
		}
		part := raw[i:min(len(raw), i+n)]
		done, err := s.Put(ctx, owner, next.ID, next.Size, part, store.SHA256Hex(part))
		if err != nil {
			t.Fatal(err)
		}
		var probe []byte
		if err := s.DB.QueryRowContext(ctx, "SELECT manifest_probe FROM artifact_files WHERE id=$1", done.ID).Scan(&probe); err != nil {
			t.Fatal(err)
		}
		if done.Ready() {
			if probe != nil || done.SHA256 != sum || done.Format != "elasticsearch-tar" || done.ArchiveSHA512 != hash {
				t.Fatalf("sealed %q, retained %d bytes", done.Format, len(probe))
			}
		} else if len(probe) == 0 || len(probe) > 256 || done.Format != "" {
			t.Fatalf("checkpoint %q %d bytes", done.Format, len(probe))
		}
	}
	for _, bad := range [][]byte{
		bytes.Replace(raw, []byte("sha512"), []byte("sha 512"), 1),
		bytes.Replace(raw, []byte("sha512"), []byte(`kind":"elasticsearch","sha512`), 1),
		append(bytes.Clone(raw), []byte(`{}`)...),
		append(bytes.Repeat([]byte("x"), n), raw...),
	} {
		file, err := s.Stage(ctx, owner, bytes.NewReader(bad))
		if err != nil || file.Format != "" || file.ArchiveSHA512 != "" {
			t.Fatalf("invalid descriptor %q: %v", file.Format, err)
		}
	}
}
