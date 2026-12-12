package httpx

import (
	"runtime/debug"
	"strings"
)

// BuildVersion and BuildTime are populated at release link time via -ldflags.
// When unset in local builds, RuntimeBuildInfo falls back to "dev" and Go VCS metadata.
var (
	BuildVersion = "dev"
	BuildTime    = ""
)

// RuntimeBuildInfo returns the running server's version and build timestamp.
func RuntimeBuildInfo() (version, buildTime string) {
	version = strings.TrimSpace(BuildVersion)
	if version == "" {
		version = "dev"
	}
	buildTime = strings.TrimSpace(BuildTime)
	if buildTime == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range info.Settings {
				if setting.Key == "vcs.time" && strings.TrimSpace(setting.Value) != "" {
					buildTime = strings.TrimSpace(setting.Value)
					break
				}
			}
		}
	}
	return version, buildTime
}
