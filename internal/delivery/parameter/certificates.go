package parameter

import (
	"hiops/internal/httpx"
)

const CertPrefix = httpx.LegacyPrefix + "/model/api/deploy/cert/parameter"
const CertificateSchema = `CREATE TABLE deploy_cert_parameter(id text PRIMARY KEY,cert_name varchar(64) NOT NULL UNIQUE,cert_value bytea NOT NULL,
 begin_time timestamp,end_time timestamp,description varchar(255),created_by text,created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text,last_updated_time timestamp NOT NULL DEFAULT now());
CREATE INDEX deploy_cert_expiry ON deploy_cert_parameter(end_time,id);
CREATE INDEX deploy_cert_updated ON deploy_cert_parameter(last_updated_time DESC,id);`
