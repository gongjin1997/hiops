package runconfig

import (
	"hiops/internal/recordformat"
	"regexp"

	"hiops/internal/httpx"
)

var (
	deploymentFunctionPattern = regexp.MustCompile(`\{Fn::(\w+)(?:\((?:(\w+)(?:,\w+)?)?\))?\}`)
)

func HasDeploymentFunction(text string) bool {
	for _, match := range deploymentFunctionPattern.FindAllStringSubmatch(text, -1) {
		if isDeploymentFunction(match[1]) {
			return true
		}
	}
	return false
}

func isDeploymentFunction(name string) bool {
	switch name {
	case "envVal", "randomPass", "randomEcsPwd", httpx.LegacyFnRandomDBPwd, recordformat.V1().Template.PasswordFunction, "randomRedisPwd", "getToken":
		return true
	default:
		return false
	}
}
