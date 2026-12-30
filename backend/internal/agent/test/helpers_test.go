package agent_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
)

type softwareFixtureTarEntry struct {
	path, target string
	kind         byte
	content      []byte
}

func softwareFixtureArchive(t *testing.T, entries []softwareFixtureTarEntry) []byte {
	t.Helper()
	var raw bytes.Buffer
	z := gzip.NewWriter(&raw)
	archive := tar.NewWriter(z)
	for _, entry := range entries {
		h := &tar.Header{Name: entry.path, Typeflag: entry.kind, Linkname: entry.target, Mode: 0755, Size: int64(len(entry.content))}
		if err := archive.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(entry.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}
