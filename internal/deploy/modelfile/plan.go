package modelfile

import (
	"strings"
)

func ModelFileContextField(text, actor, app string) string {
	return strings.NewReplacer("[userid]", actor, "[appid]", app).Replace(text)
}
