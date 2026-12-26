// Package configcenter keeps the configuration items, labels, master data and dictionaries of an environment.
package configcenter

import (
	"net/http"
)

type Options struct {
	ProjectID         string
	DefaultAppID      string
	DefaultEnterprise string
	WorkKey           string
	Audit             func(*http.Request, string, string)
}
