package app

const defaultInstalledEnvironment = "main"

func (s *Server) LegacyProject() string {
	if s.options.LegacyProject != "" {
		return s.options.LegacyProject
	}
	return defaultInstalledEnvironment
}
func (s *Server) LegacyAppID() string {
	if s.options.LegacyAppID != "" {
		return s.options.LegacyAppID
	}
	return s.LegacyProject()
}
