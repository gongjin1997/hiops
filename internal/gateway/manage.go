package gateway

import (
	"hiops/internal/httpx"
)

const RouterPrefix = httpx.LegacyPrefix + "/runtime/routerManage"

const ManageSchema = `
ALTER TABLE legacy_runtime_router ADD COLUMN name text;
CREATE INDEX legacy_runtime_router_name ON legacy_runtime_router(name);
CREATE INDEX legacy_limit_config_appkey ON legacy_limit_config((payload->>'appKey'));
CREATE INDEX legacy_limit_config_router ON legacy_limit_config((payload->>'routerId'));
`
