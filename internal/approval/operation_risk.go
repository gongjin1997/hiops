// Package approval implements high-risk operation approval orders, grants, and policies.
package approval

import (
	"hiops/internal/store"
)

// The operator, the decision-maker and the session that receives a grant are
// recorded independently. A grant can authorize exactly one matching action.
const Schema = `
CREATE TABLE ` + store.BootstrapTablePrefix + `operation_risk_orders (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 requester text NOT NULL REFERENCES users(id),
 operation text NOT NULL,
 resource text NOT NULL,
 rule_id integer NOT NULL CHECK (rule_id >= 0),
 reason text NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected','revoked')),
 decided_by text REFERENCES users(id),
 decision_reason text,
 decided_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 expires_at timestamptz NOT NULL,
 consumed_at timestamptz,
 CHECK ((decided_by IS NOT NULL) = (status <> 'pending')),
 CHECK ((decided_at IS NOT NULL) = (status <> 'pending')),
 CHECK (decided_by IS NULL OR decided_by <> requester),
 CHECK (consumed_at IS NULL OR status = 'approved')
);
CREATE INDEX ` + store.BootstrapTablePrefix + `operation_risk_orders_project ON ` + store.BootstrapTablePrefix + `operation_risk_orders(project_id,created_at DESC,id);
CREATE TABLE ` + store.BootstrapTablePrefix + `operation_risk_grants (
 token_hash text PRIMARY KEY,
 order_id text NOT NULL UNIQUE REFERENCES ` + store.BootstrapTablePrefix + `operation_risk_orders(id) ON DELETE CASCADE,
 session_hash text NOT NULL,
 expires_at timestamptz NOT NULL
);
CREATE TABLE ` + store.BootstrapTablePrefix + `operation_risk_policies (
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 operation text NOT NULL,
 enabled boolean NOT NULL,
 updated_by text NOT NULL REFERENCES users(id),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project_id,operation)
);
`
