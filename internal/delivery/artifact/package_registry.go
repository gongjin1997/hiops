package artifact

import (
	"hiops/internal/store"
)

const PackageSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `package_versions(
 id text PRIMARY KEY DEFAULT replace(gen_random_uuid()::text,'-',''), metadata jsonb NOT NULL CHECK(jsonb_typeof(metadata)='object'),
 created timestamptz NOT NULL DEFAULT now());
CREATE INDEX ` + store.BootstrapTablePrefix + `package_version_key ON ` + store.BootstrapTablePrefix + `package_versions((metadata->>'name'),(metadata->>'version'),created DESC);
CREATE INDEX ` + store.BootstrapTablePrefix + `package_version_category ON ` + store.BootstrapTablePrefix + `package_versions((metadata->>'projectcode'),created DESC);
CREATE TABLE ` + store.BootstrapTablePrefix + `package_items(
 id text PRIMARY KEY DEFAULT replace(gen_random_uuid()::text,'-',''), version_id text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `package_versions(id) ON DELETE CASCADE,
 metadata jsonb NOT NULL CHECK(jsonb_typeof(metadata)='object'), sequence_no bigint NOT NULL);
CREATE INDEX ` + store.BootstrapTablePrefix + `package_items_version ON ` + store.BootstrapTablePrefix + `package_items(version_id,sequence_no DESC);`

// PackageWorkSchema defines the package worker queue table referenced by both
// package registry guards and kitting work processors.
const PackageWorkSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `package_work (
 item text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `package_items(id) ON DELETE CASCADE,
 field text NOT NULL CHECK(field IN ('isorigpackexist','iscurrpackexist','ismidpackexist')),
 kind text NOT NULL CHECK(kind IN ('check','copy')), source_path text NOT NULL,target_path text NOT NULL DEFAULT '',
 created timestamptz NOT NULL DEFAULT now(), claim text, expires timestamptz, PRIMARY KEY(item,field));
CREATE INDEX ` + store.BootstrapTablePrefix + `package_work_ready ON ` + store.BootstrapTablePrefix + `package_work(created,item);`

// KittingWorkSchema extends the shared leased queue without changing existing
// checks, copies, or their reference identities.
const KittingWorkSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `package_work DROP CONSTRAINT ` + store.BootstrapTablePrefix + `package_work_kind_check;
ALTER TABLE ` + store.BootstrapTablePrefix + `package_work ADD CONSTRAINT ` + store.BootstrapTablePrefix + `package_work_kind_check
 CHECK(kind IN ('check','copy','extract','image'));
`
