// Package scheduler implements the unified database-backed background task scheduler
// specified in 方案 3.8 and P4-16.
//
// Each background task class registers a name, poll interval, per-environment
// concurrency limit, and lease duration. Workers claim due tasks atomically with
// FOR UPDATE SKIP LOCKED and a monotonically increasing attempt fencing token,
// renew leases while running, commit business results and task completion in the
// same transaction, and park uncertain external requests in the "reconcile"
// ("待核对") state rather than sending them twice.
package scheduler

// PlatformEnv is the logical environment label used for platform-scoped tasks
// that do not belong to a single business environment.
const PlatformEnv = "_platform"
