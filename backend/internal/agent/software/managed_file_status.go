package software

import (
	"os"
	"path/filepath"
	"strings"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

// managedFileStatus describes files in the active installation for a locally
// configured application. It never returns paths or file contents.
func ManagedFileStatus(root string, key ServiceKey) agentproto.ManagedFiles {
	item := agentproto.ManagedFiles{Application: key.Application, Environment: key.Environment, Status: "unavailable"}
	if !transport.ApplicationPattern.MatchString(key.Application) || !transport.SafeComponent(key.Environment, 80) {
		return item
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return item
	}
	defer directory.Close()
	environment := filepath.Join(key.Application, key.Environment)
	for _, name := range []string{key.Application, environment} {
		info, err := directory.Lstat(name)
		if os.IsNotExist(err) {
			item.Status = "absent"
			return item
		}
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return item
		}
	}
	current, err := directory.Readlink(filepath.Join(environment, "current"))
	if err != nil {
		if os.IsNotExist(err) {
			item.Status = "absent"
		}
		return item
	}
	version, found := strings.CutPrefix(current, "versions/")
	if !found || !safeInstallKey(version) {
		return item
	}
	versions := filepath.Join(environment, "versions")
	revision := filepath.Join(versions, version)
	for _, name := range []string{versions, revision} {
		info, err := directory.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return item
		}
	}
	for _, entry := range []struct {
		name string
		size *int64
	}{{"payload", &item.ArtifactBytes}, {"config", &item.ConfigurationBytes}, {"manifest.json", nil}} {
		info, err := directory.Lstat(filepath.Join(revision, entry.name))
		if err != nil || !info.Mode().IsRegular() {
			return item
		}
		if entry.size != nil {
			*entry.size = info.Size()
		}
	}
	if item.ArtifactBytes < 1 || item.ArtifactBytes > transport.MaxArtifact || item.ConfigurationBytes > transport.MaxConfig {
		return item
	}
	item.Status = "present"
	return item
}

func (a *Manager) LocalManagedFiles() []agentproto.ManagedFiles {
	items := make([]agentproto.ManagedFiles, 0, len(a.Policies()))
	for key := range a.Policies() {
		items = append(items, ManagedFileStatus(a.Opts.Root, key))
	}
	return items
}
