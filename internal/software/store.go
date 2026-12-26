package software

import (
	"time"
)

const Schema = `
CREATE TABLE ops_soft_version_manager_t (
 id varchar(50) PRIMARY KEY,
 appid varchar(100),
 project_id text,
 project_name text,
 micro_service text,
 four_type text,
 four_number text,
 tag text,
 change_content text,
 file_name text,
 file_url text,
 version_type text,
 version_no text,
 source varchar(10),
 plan_implementer text,
 release_time timestamptz(6),
 created_by varchar(50),
 created_date timestamptz(6),
 last_updated_by varchar(50),
 last_updated_date timestamptz(6)
);
CREATE INDEX legacy_software_updated ON ops_soft_version_manager_t(last_updated_date DESC,id);
CREATE TABLE ops_file_t (
 id varchar(32) PRIMARY KEY,
 file_name varchar(1024),
 version varchar(32),
 file_url varchar(1024),
 signature_url varchar(1024),
 type varchar(32),
 body text,
 source varchar(32),
 file_md5 varchar(1024),
 s3_file_oid varchar(32),
 file_size varchar(32),
 appid varchar(100),
 created_date timestamptz(6),
 created_by varchar(32),
 last_updated_by varchar(32),
 last_updated_date timestamptz(6)
);
CREATE INDEX legacy_software_file_url ON ops_file_t(file_url,created_date DESC);
CREATE TABLE ops_softversion_package_relations_t (
 id varchar(64) PRIMARY KEY,
 file_id varchar(32),
 external_id varchar(64),
 type varchar(32),
 created_date varchar(32),
 created_by varchar(32)
);
CREATE INDEX legacy_software_file_reference ON ops_softversion_package_relations_t(file_id);
CREATE INDEX legacy_software_external_reference ON ops_softversion_package_relations_t(external_id);
`

// File describes the repository metadata joined when an existing package is
// published as a software version. URL is the repository object key.
type File struct {
	ID          string
	URL         string
	AppID       string
	Name        string
	Version     string
	Source      string
	CreatedDate time.Time
}
