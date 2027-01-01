package scriptread

import "maps"

var platformScriptRules = map[string]string{
	"HIOPS_ACTION":       `install|upgrade|rollback|uninstall|check`,
	"HIOPS_PRODUCT":      `[^\x00]*`,
	"HIOPS_PORT":         `[0-9]{0,5}`,
	"HIOPS_SERVICE":      `[^\x00]*`,
	"HIOPS_VERSION":      `[^\x00]*`,
	"HIOPS_FROM_VERSION": `[^\x00]*`,
	"HIOPS_HOST":         `[^\x00]*`,
	"HIOPS_ARTIFACT_DIR": `[^\x00]*`,
}

// IsPlatformParam marks values supplied by the platform per target.
func IsPlatformParam(key string) bool {
	_, ok := platformScriptRules[key]
	return ok
}

// PlatformRules starts a new product registration with the parameters supplied per target.
func PlatformRules() map[string]string {
	return maps.Clone(platformScriptRules)
}
