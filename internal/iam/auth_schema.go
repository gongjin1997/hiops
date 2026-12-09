package iam

// AuthSecuritySchema defines authentication hardening, MFA, session tracking,
// password history, lockout, and optional OIDC/LDAP SSO tables (Migration v106, 方案 7.2/7.7).
const AuthSecuritySchema = `
ALTER TABLE users
 ADD COLUMN IF NOT EXISTS email text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS password_updated_at timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN IF NOT EXISTS must_change_password boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS locked_until timestamptz;

ALTER TABLE sessions
 ADD COLUMN IF NOT EXISTS id text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN IF NOT EXISTS last_seen_at timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN IF NOT EXISTS ip_address text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS user_agent text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS csrf_token text NOT NULL DEFAULT '';

UPDATE sessions SET id = substr(token_hash, 1, 24) WHERE id = '';
CREATE INDEX IF NOT EXISTS sessions_user_created ON sessions(user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS iam_password_history(
 id text PRIMARY KEY,
 user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 password_hash text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS iam_password_history_user_time ON iam_password_history(user_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS iam_login_attempts(
 id bigserial PRIMARY KEY,
 username text NOT NULL,
 source_ip text NOT NULL DEFAULT '',
 succeeded boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS iam_login_attempts_user_time ON iam_login_attempts(username, created_at DESC);
CREATE INDEX IF NOT EXISTS iam_login_attempts_ip_time ON iam_login_attempts(source_ip, created_at DESC);

CREATE TABLE IF NOT EXISTS iam_mfa(
 user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 secret_ciphertext bytea NOT NULL,
 enabled boolean NOT NULL DEFAULT false,
 recovery_hashes jsonb NOT NULL DEFAULT '[]'::jsonb,
 verified_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam_auth_settings(
 id text PRIMARY KEY,
 enforce_admin_mfa boolean NOT NULL DEFAULT false,
 password_expiry_days int NOT NULL DEFAULT 90 CHECK (password_expiry_days >= 1 AND password_expiry_days <= 3650),
 password_notice_days int NOT NULL DEFAULT 7 CHECK (password_notice_days >= 0 AND password_notice_days <= 90),
 max_concurrent_sessions int NOT NULL DEFAULT 5 CHECK (max_concurrent_sessions >= 1 AND max_concurrent_sessions <= 50),
 idle_timeout_minutes int NOT NULL DEFAULT 30 CHECK (idle_timeout_minutes >= 1 AND idle_timeout_minutes <= 1440),
 absolute_timeout_hours int NOT NULL DEFAULT 12 CHECK (absolute_timeout_hours >= 1 AND absolute_timeout_hours <= 168),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO iam_auth_settings(id) VALUES('default') ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS iam_sso_providers(
 id text PRIMARY KEY,
 kind text NOT NULL UNIQUE CHECK (kind IN ('oidc','ldap')),
 name text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT false,
 auto_provision boolean NOT NULL DEFAULT false,
 config_json jsonb NOT NULL DEFAULT '{}'::jsonb,
 secret_ciphertext bytea,
 group_mapping jsonb NOT NULL DEFAULT '{}'::jsonb,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam_user_identities(
 provider_id text NOT NULL,
 external_subject text NOT NULL,
 user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 external_username text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(provider_id, external_subject),
 UNIQUE(provider_id, user_id)
);
`
