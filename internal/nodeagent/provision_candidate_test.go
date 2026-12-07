package nodeagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"liveops/internal/nodeprovision"
)

func TestStageSelectedPreviouslyReportedLocalCandidate(t *testing.T) {
	releases, state := t.TempDir(), t.TempDir()
	version := "1.0.0"
	data := []byte("locally approved release")
	raw := sha256.Sum256(data)
	digest := hex.EncodeToString(raw[:])
	writeJSON := func(path string, input any) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	trust := filepath.Join(state, "trust.json")
	writeJSON(trust, map[string]string{version: digest})
	writeJSON(filepath.Join(releases, "release.json"), nodeprovision.Candidate{Role: "agent", Version: "2.0.0", Digest: digest})
	dir := filepath.Join(releases, version)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(dir, "liveops-agent")
	if err := os.WriteFile(candidate, data, 0700); err != nil {
		t.Fatal(err)
	}
	s := agentSupervisor{opts: SupervisorOptions{Role: "agent", TrustFile: trust, StateDir: state, ReleasesDir: releases}}
	spec := nodeprovision.Candidate{Role: "agent", Version: version, Digest: digest}
	stage, err := s.stage(spec)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(stage)
	if err != nil || string(file) != string(data) {
		t.Fatalf("staged bytes differ: %q (%v)", file, err)
	}
	if err := os.WriteFile(candidate, []byte("changed payload"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.stage(spec); err == nil {
		t.Fatal("changed candidate was accepted")
	}
	if err := os.WriteFile(candidate, data, 0700); err != nil {
		t.Fatal(err)
	}
	writeJSON(trust, map[string]string{})
	if _, err := s.stage(spec); err == nil {
		t.Fatal("revoked candidate was accepted")
	}
}
