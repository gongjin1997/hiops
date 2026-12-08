package delivery

import (
	"hiops/internal/store"
)

// KittingWorkSchema extends the shared leased queue without changing existing
// checks, copies, or their reference identities.
const KittingWorkSchema = `
ALTER TABLE ` + store.LegacyTablePrefix + `package_work DROP CONSTRAINT ` + store.LegacyTablePrefix + `package_work_kind_check;
ALTER TABLE ` + store.LegacyTablePrefix + `package_work ADD CONSTRAINT ` + store.LegacyTablePrefix + `package_work_kind_check
 CHECK(kind IN ('check','copy','extract','image'));
`
