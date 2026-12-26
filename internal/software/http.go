// Package legacysoftware serves the software-version controller from ops-foundation.
package software

import (
	"context"
	"hiops/internal/httpx"
)

const Prefix = httpx.LegacyPrefix + "/foundation/api/software-version"

type Options struct {
	AllowManualUpload bool
	// ManualUploadEnabled dynamically reads software.manual_upload from system_settings
	// when non-nil; returns (enabled, configured).
	ManualUploadEnabled func(context.Context) (bool, bool)
	// DeleteObject removes a repository object when its last reference is
	// deleted. It must enforce the authorized application's repository scope.
	DeleteObject func(context.Context, string, string) error
}
