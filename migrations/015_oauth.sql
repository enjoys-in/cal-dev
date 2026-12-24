-- 015: CalDev's own OAuth 2.1 authorization server for MCP clients (CALDEV_MODE=standalone).
--
-- Claude, ChatGPT and other MCP clients register themselves (POST /oauth/register), the user signs
-- in with email + app password and allows access (/oauth/authorize), and the client exchanges the
-- code for a 1-hour access token (JWT, typ at+jwt) and a refresh token (/oauth/token). Only hashes
-- of codes, secrets and refresh tokens are stored. In airsend mode these tables stay empty.

-- OAuth clients registered with CalDev's own authorization server (RFC 7591), standalone only (015)
CREATE TABLE IF NOT EXISTS oauth_clients (
    client_id          VARCHAR(64)   PRIMARY KEY,
    client_secret_hash CHAR(64),                     -- hex SHA-256; NULL for a public client
    client_name        VARCHAR(200)  NOT NULL DEFAULT '',
    redirect_uris      TEXT[]        NOT NULL,
    auth_method        VARCHAR(32)   NOT NULL,       -- none | client_secret_post | client_secret_basic
    created_at         TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    last_used_at       TIMESTAMPTZ
);

-- Authorization codes: single use, a few minutes (015)
CREATE TABLE IF NOT EXISTS oauth_codes (
    code_hash      CHAR(64)      PRIMARY KEY,         -- hex SHA-256 of the code
    client_id      VARCHAR(64)   NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
    user_id        INTEGER       NOT NULL,            -- references mail_accounts(id)
    redirect_uri   TEXT          NOT NULL,
    code_challenge VARCHAR(128)  NOT NULL,            -- PKCE S256
    scope          VARCHAR(255)  NOT NULL,
    resource       TEXT          NOT NULL,
    family_id      UUID          NOT NULL,            -- the refresh tokens issued for this code
    expires_at     TIMESTAMPTZ   NOT NULL,
    used_at        TIMESTAMPTZ
);

-- Refresh tokens, rotated on every use; a family is one sign-in (015)
CREATE TABLE IF NOT EXISTS oauth_refresh_tokens (
    token_hash  CHAR(64)      PRIMARY KEY,            -- hex SHA-256 of the token
    family_id   UUID          NOT NULL,
    client_id   VARCHAR(64)   NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
    user_id     INTEGER       NOT NULL,               -- references mail_accounts(id)
    scope       VARCHAR(255)  NOT NULL,
    resource    TEXT          NOT NULL,
    created_at  TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ   NOT NULL,
    used_at     TIMESTAMPTZ,                          -- replaced by a newer token
    revoked_at  TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_caldev_oauth_refresh_family ON oauth_refresh_tokens(family_id);
CREATE INDEX IF NOT EXISTS idx_caldev_oauth_refresh_user ON oauth_refresh_tokens(user_id, client_id);
