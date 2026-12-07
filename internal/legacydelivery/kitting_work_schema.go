package legacydelivery

// KittingWorkSchema extends the shared leased queue without changing existing
// checks, copies, or their reference identities.
const KittingWorkSchema = `
ALTER TABLE liveops_package_work DROP CONSTRAINT liveops_package_work_kind_check;
ALTER TABLE liveops_package_work ADD CONSTRAINT liveops_package_work_kind_check
 CHECK(kind IN ('check','copy','extract','image'));
`
