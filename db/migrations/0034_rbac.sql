-- Roles, permissions and login audit; login moves onto users (#790, phase 3).
-- Ported from AntiFox (AGPL-3.0), db/rbac.go and db/audit.go (schema only; the
-- tables are ARTEX's own and build on 0029_users.sql).
--
-- After this migration login reads users.password_hash and the session check
-- compares the token's version with users.token_version. The existing ARTEX
-- account keeps its password: its bcrypt hash and password version move from
-- the settings rows auth.password_hash / auth.password_version onto its users
-- row, and it is bound to the admin role. Tokens issued before the upgrade
-- carry subject "ARTEX" and that version, so they stay valid.
--
-- Every CHECK constraint is named. References to users(id) from history
-- (auth_audit) use ON DELETE SET NULL, as 0029 asks.

ALTER TABLE users ADD COLUMN IF NOT EXISTS token_version BIGINT NOT NULL DEFAULT 0;
-- Set for an admin account created through the API: its first login may only
-- change the password. Never set for the migrated ARTEX account.
ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change_password BOOLEAN NOT NULL DEFAULT FALSE;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'users_token_version_nonneg') THEN
        ALTER TABLE users ADD CONSTRAINT users_token_version_nonneg CHECK (token_version >= 0);
    END IF;
END $$;

-- A role is a set of (resource, action) grants. System roles (admin, operator,
-- viewer) are rebuilt by the server at every start and cannot be edited.
-- scope is AntiFox's resource scope (all, assigned, own). It is stored and
-- shown; the server does not filter rows by it yet.
CREATE TABLE IF NOT EXISTS rbac_roles (
    id          TEXT PRIMARY KEY
                CONSTRAINT rbac_roles_id_valid CHECK (id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    name        TEXT NOT NULL
                CONSTRAINT rbac_roles_name_valid CHECK (btrim(name) <> '' AND length(name) <= 128),
    description TEXT NOT NULL DEFAULT ''
                CONSTRAINT rbac_roles_description_len CHECK (length(description) <= 1024),
    scope       TEXT NOT NULL DEFAULT 'all'
                CONSTRAINT rbac_roles_scope_valid CHECK (scope IN ('all', 'assigned', 'own')),
    is_system   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS rbac_role_permissions (
    role_id  TEXT NOT NULL REFERENCES rbac_roles(id) ON DELETE CASCADE,
    resource TEXT NOT NULL
             CONSTRAINT rbac_role_permissions_resource_valid CHECK (resource ~ '^[a-z][a-z_]{0,31}$'),
    action   TEXT NOT NULL
             CONSTRAINT rbac_role_permissions_action_valid CHECK (action IN ('read', 'write', 'delete')),
    PRIMARY KEY (role_id, resource, action)
);

CREATE TABLE IF NOT EXISTS rbac_user_roles (
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id    TEXT NOT NULL REFERENCES rbac_roles(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, role_id)
);

CREATE INDEX IF NOT EXISTS idx_rbac_user_roles_role ON rbac_user_roles (role_id);

-- Login and account-management audit. username is what was typed or the
-- account acted on, kept even after the user row is deleted.
CREATE TABLE IF NOT EXISTS auth_audit (
    id         BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    user_id    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    username   TEXT NOT NULL DEFAULT ''
               CONSTRAINT auth_audit_username_len CHECK (length(username) <= 128),
    actor      TEXT NOT NULL DEFAULT ''
               CONSTRAINT auth_audit_actor_len CHECK (length(actor) <= 128),
    action     TEXT NOT NULL
               CONSTRAINT auth_audit_action_valid CHECK (action ~ '^[a-z][a-z_.]{0,63}$'),
    result     TEXT NOT NULL
               CONSTRAINT auth_audit_result_valid CHECK (result IN ('success', 'failure')),
    client_ip  TEXT NOT NULL DEFAULT ''
               CONSTRAINT auth_audit_client_ip_len CHECK (octet_length(client_ip) <= 64),
    message    TEXT NOT NULL DEFAULT ''
               CONSTRAINT auth_audit_message_len CHECK (octet_length(message) <= 1024)
);

CREATE INDEX IF NOT EXISTS idx_auth_audit_created ON auth_audit (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_auth_audit_user ON auth_audit (user_id);

-- System roles; their grants are written by the server (db.EnsureRBAC).
INSERT INTO rbac_roles (id, name, description, scope, is_system) VALUES
    ('admin', 'Administrator', 'Full access, including users, roles and system settings', 'all', TRUE),
    ('operator', 'Operator', 'Runs tasks and works findings, assets and traffic; cannot manage users, LLM, MCP, tools or system settings', 'all', TRUE),
    ('viewer', 'Viewer', 'Read-only access to tasks, findings, assets and traffic', 'all', TRUE)
ON CONFLICT (id) DO NOTHING;

-- Move the ARTEX password onto its users row. Only a row without a hash is
-- filled, so a rerun or a password already set on the row is left alone.
UPDATE users u SET password_hash = s.value, updated_at = now()
FROM settings s
WHERE s.key = 'auth.password_hash' AND s.value <> ''
  AND lower(u.username) = 'artex' AND u.source = 'local' AND u.password_hash IS NULL;

-- Carry the password version over, so tokens issued before the upgrade
-- (which carry it) keep working. Only raised, never lowered.
UPDATE users u SET token_version = s.value::bigint
FROM settings s
WHERE s.key = 'auth.password_version' AND s.value ~ '^[0-9]{1,18}$'
  AND lower(u.username) = 'artex' AND u.token_version < s.value::bigint;

-- The settings copies would go stale on the next password change (and stay a
-- valid old password for a downgraded binary), so they are removed once the
-- hash is on the row.
DELETE FROM settings
WHERE key IN ('auth.password_hash', 'auth.password_version')
  AND EXISTS (SELECT 1 FROM users WHERE lower(username) = 'artex' AND password_hash IS NOT NULL);

-- The existing account is the first admin.
INSERT INTO rbac_user_roles (user_id, role_id)
SELECT id, 'admin' FROM users WHERE lower(username) = 'artex'
ON CONFLICT DO NOTHING;
