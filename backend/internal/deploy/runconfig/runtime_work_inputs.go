package runconfig

import (
	"hiops/internal/store"
)

const RuntimeWorkSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `appmodel_runtime_work (
 job_id text PRIMARY KEY,
 family text NOT NULL DEFAULT 'dp_appmodel_job_t' CHECK (family='dp_appmodel_job_t'),
 app_id text NOT NULL, actor text NOT NULL, binding text NOT NULL, action text NOT NULL,
 sealed_inputs bytea NOT NULL,
 pending_task text, pending_item integer, pending_attempt text, pending_request bytea,
 CHECK (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=0 OR
   (num_nonnulls(pending_task,pending_item,pending_attempt,pending_request)=4 AND pending_task<>'' AND pending_item>=0 AND pending_attempt<>'' AND octet_length(pending_request)>0)),
 FOREIGN KEY (family,job_id) REFERENCES ` + store.BootstrapTablePrefix + `deployment_doc(family,id) ON DELETE CASCADE
);`
