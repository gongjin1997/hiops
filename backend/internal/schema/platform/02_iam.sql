-- 账号、登录、成员和访问令牌。

-- 平台账号。
CREATE TABLE iam_users (
 id text PRIMARY KEY,
 username text NOT NULL UNIQUE,
 name text NOT NULL,
 password_hash text NOT NULL,
 is_admin boolean NOT NULL DEFAULT false,
 account_status text NOT NULL DEFAULT 'active' CHECK (account_status IN ('active','pending','disabled')),
 email text NOT NULL DEFAULT '',
 password_updated_at timestamptz NOT NULL DEFAULT now(),
 must_change_password boolean NOT NULL DEFAULT false,
 locked_until timestamptz,
 description text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 temp_password_expires_at timestamptz
);

-- 谁在哪个环境、是什么级别。
CREATE TABLE iam_memberships (
 environment_id text REFERENCES env_environments ON DELETE CASCADE,
 user_id text REFERENCES iam_users ON DELETE CASCADE,
 level text NOT NULL CHECK (level IN ('manage','operate','read')),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, user_id)
);
CREATE INDEX ON iam_memberships (user_id, environment_id);

-- 登录安全策略，只有一行。
CREATE TABLE iam_auth_settings (
 id text PRIMARY KEY,
 enforce_admin_mfa boolean NOT NULL DEFAULT false,
 password_expiry_days integer NOT NULL DEFAULT 90 CHECK (password_expiry_days BETWEEN 1 AND 3650),
 password_notice_days integer NOT NULL DEFAULT 7 CHECK (password_notice_days BETWEEN 0 AND 90),
 max_concurrent_sessions integer NOT NULL DEFAULT 5 CHECK (max_concurrent_sessions BETWEEN 1 AND 50),
 idle_timeout_minutes integer NOT NULL DEFAULT 30 CHECK (idle_timeout_minutes BETWEEN 1 AND 1440),
 absolute_timeout_hours integer NOT NULL DEFAULT 12 CHECK (absolute_timeout_hours BETWEEN 1 AND 168),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

-- 登录会话，只存令牌的摘要。
CREATE TABLE iam_sessions (
 token_hash text PRIMARY KEY,
 user_id text NOT NULL REFERENCES iam_users,
 expires_at timestamptz NOT NULL,
 environment_id text,
 id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 last_seen_at timestamptz NOT NULL DEFAULT now(),
 ip_address text NOT NULL DEFAULT '',
 user_agent text NOT NULL DEFAULT '',
 csrf_token text NOT NULL DEFAULT ''
);
CREATE INDEX ON iam_sessions (environment_id, user_id) WHERE environment_id IS NOT NULL;
CREATE INDEX ON iam_sessions (expires_at);
CREATE INDEX ON iam_sessions (user_id, created_at DESC);

-- 登录尝试，用来限制连续失败。
CREATE TABLE iam_login_attempts (
 id bigserial PRIMARY KEY,
 username text NOT NULL,
 source_ip text NOT NULL DEFAULT '',
 succeeded boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON iam_login_attempts (source_ip, created_at DESC);
CREATE INDEX ON iam_login_attempts (username, created_at DESC);

-- 用过的口令摘要，防止重复使用。
CREATE TABLE iam_password_history (
 id text PRIMARY KEY,
 user_id text NOT NULL REFERENCES iam_users ON DELETE CASCADE,
 password_hash text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON iam_password_history (user_id, created_at DESC, id DESC);

-- 两步验证。
CREATE TABLE iam_mfa (
 user_id text PRIMARY KEY REFERENCES iam_users ON DELETE CASCADE,
 secret_ciphertext bytea NOT NULL,
 enabled boolean NOT NULL DEFAULT false,
 recovery_hashes jsonb NOT NULL DEFAULT '[]',
 verified_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 last_used_step bigint NOT NULL DEFAULT 0
);

-- 个人访问令牌，只存摘要。
CREATE TABLE iam_tokens (
 id text PRIMARY KEY,
 name text NOT NULL,
 owner_type text NOT NULL CHECK (owner_type IN ('user','service_account')),
 owner_id text NOT NULL,
 token_prefix text NOT NULL,
 token_hash text NOT NULL UNIQUE,
 scope_envs jsonb NOT NULL DEFAULT '[]',
 scope_permissions jsonb NOT NULL DEFAULT '[]',
 expires_at timestamptz NOT NULL,
 last_used_at timestamptz,
 last_used_ip text NOT NULL DEFAULT '',
 revoked_at timestamptz,
 revoked_by text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON iam_tokens (owner_type, owner_id, created_at DESC);

-- 单点登录和 LDAP 的配置，密钥加密。
CREATE TABLE iam_sso_providers (
 id text PRIMARY KEY,
 kind text NOT NULL UNIQUE CHECK (kind IN ('oidc','ldap')),
 name text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT false,
 auto_provision boolean NOT NULL DEFAULT false,
 config_json jsonb NOT NULL DEFAULT '{}',
 secret_ciphertext bytea,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

-- 外部账号和平台账号的对应。
CREATE TABLE iam_user_identities (
 provider_id text,
 external_subject text,
 user_id text NOT NULL REFERENCES iam_users ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (provider_id, external_subject),
 UNIQUE (provider_id, user_id)
);

-- 单点登录跳转途中的一次性状态。
CREATE TABLE iam_oidc_states (
 state_hash text PRIMARY KEY,
 nonce text NOT NULL,
 verifier text NOT NULL,
 browser_hash text NOT NULL,
 expires_at timestamptz NOT NULL
);
CREATE INDEX ON iam_oidc_states (expires_at);

-- 菜单的显示名称、开关和顺序。
CREATE TABLE iam_menu_settings (
 menu_key text PRIMARY KEY,
 display_name text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 show_order integer NOT NULL DEFAULT 0,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO iam_auth_settings(id) VALUES ('default');
