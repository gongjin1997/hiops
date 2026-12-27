package app

import "hiops/internal/store"

func (s *Server) LegacyProject() string {
	if s.options.LegacyProject != "" {
		return s.options.LegacyProject
	}
	return store.InstalledEnvironment
}
func (s *Server) LegacyAppID() string {
	if s.options.LegacyAppID != "" {
		return s.options.LegacyAppID
	}
	return s.LegacyProject()
}

// Only the installed environment may use a configured legacy application ID.
func (s *Server) environmentAppID(env string) string {
	if env == s.LegacyProject() {
		return s.LegacyAppID()
	}
	return env
}
