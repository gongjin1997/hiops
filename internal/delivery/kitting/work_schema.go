package kitting

import (
	"hiops/internal/store"
)

// KittingWorkSchema extends the shared leased queue without changing existing
// checks, copies, or their reference identities.
const KittingWorkSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `package_work DROP CONSTRAINT ` + store.BootstrapTablePrefix + `package_work_kind_check;
ALTER TABLE ` + store.BootstrapTablePrefix + `package_work ADD CONSTRAINT ` + store.BootstrapTablePrefix + `package_work_kind_check
 CHECK(kind IN ('check','copy','extract','image'));
`
