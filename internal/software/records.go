package software

import (
	"hiops/internal/httpx"
)

const RecordPrefix = httpx.LegacyPrefix + "/foundation/api/softVersionOperaRecord"

// RecordSchema is the migration for the operational release history mapper.
const RecordSchema = `
CREATE TABLE ops_softversion_release_operarecord_t (
 id varchar(50) PRIMARY KEY,
 app_name text,
 appid text,
 micro_version_id text,
 micro_service text,
 file_name text,
 change_content text,
 version_type text,
 version_no text,
 four_type text,
 four_number text,
 change_app text,
 tag text,
 implementor text,
 release_time text,
 release_status integer,
 status_update_time timestamptz(6),
 name_cn text,
 prod_name_cn text,
 sub_prod_name_cn text,
 file_url text
);
CREATE INDEX legacy_software_record_updated ON ops_softversion_release_operarecord_t(status_update_time DESC);
CREATE INDEX legacy_software_record_microversion ON ops_softversion_release_operarecord_t(micro_version_id);
`
