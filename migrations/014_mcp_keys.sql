-- 014: personal MCP API keys issued by CalDev itself (POST /api/mcp-keys).
--
-- Used only with CALDEV_MODE=standalone. A signed-in user creates a key for an MCP client (Claude
-- Code, Cursor, scripts) and sends it as Authorization: Bearer as_mcp_... on /mcp. The key is shown
-- once; only its SHA-256 is stored. In airsend mode as_mcp_ keys are issued and checked by Airsend
-- and this table stays empty.

CREATE TABLE IF NOT EXISTS mcp_keys (
    id            UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id       INTEGER      NOT NULL,          -- mail_accounts.id of the owner
    label         VARCHAR(255) NOT NULL DEFAULT '',
    key_prefix    VARCHAR(16)  NOT NULL,          -- first characters, to recognise a key in lists
    key_hash      CHAR(64)     NOT NULL UNIQUE,   -- hex SHA-256 of the full key
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at    TIMESTAMPTZ,                    -- NULL = never
    last_used_at  TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_caldev_mcp_keys_user ON mcp_keys(user_id);
