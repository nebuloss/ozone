-- ozone's database: everything the web UI edits. config.yaml keeps what
-- provisioning owns (the agent's identity, the certificate files, how the
-- UI is reached); everything else is here.

-- The one account of the web UI. A single row; none means first run.
CREATE TABLE admin (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    user          TEXT    NOT NULL,
    password_hash TEXT    NOT NULL, -- argon2id, PHC string
    created_at    INTEGER NOT NULL, -- Unix milliseconds
    updated_at    INTEGER NOT NULL
);

-- Agent-wide settings: one row, always there. Lists are JSON arrays of
-- strings.
CREATE TABLE settings (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    proxy_protocol TEXT    NOT NULL DEFAULT '[]', -- load balancers allowed to send PROXY
    dns_enabled    INTEGER NOT NULL DEFAULT 0 CHECK (dns_enabled IN (0, 1)),
    dns_listen     TEXT    NOT NULL DEFAULT '[]', -- empty: the agent's address
    dns_allow      TEXT    NOT NULL DEFAULT '[]'
);
INSERT INTO settings (id) VALUES (1);

-- The suffixes the agent serves.
CREATE TABLE zones (
    suffix TEXT PRIMARY KEY,
    mode   TEXT NOT NULL CHECK (mode IN ('authoritative', 'explicit', 'none'))
);

-- DNS servers names are forwarded to. A server with no names is a
-- default: defaults are tried in position order for every other name.
CREATE TABLE dns_servers (
    id           INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL UNIQUE,
    names        TEXT    NOT NULL DEFAULT '[]', -- names (and all below) it answers
    except_names TEXT    NOT NULL DEFAULT '[]', -- names below those it doesn't
    reject       TEXT    NOT NULL DEFAULT '[]', -- CIDRs: an answer in one is a failure
    no_fallback  INTEGER NOT NULL DEFAULT 0 CHECK (no_fallback IN (0, 1)),
    position     INTEGER NOT NULL
);

CREATE TABLE dns_upstreams (
    server_id   INTEGER NOT NULL REFERENCES dns_servers (id) ON DELETE CASCADE,
    position    INTEGER NOT NULL,
    proto       TEXT    NOT NULL CHECK (proto IN ('udp', 'tcp', 'tls')),
    addr        TEXT    NOT NULL,
    server_name TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (server_id, position)
);

-- Static A, AAAA and CNAME records, answered before anything is forwarded.
CREATE TABLE dns_records (
    id    INTEGER PRIMARY KEY,
    name  TEXT NOT NULL,
    type  TEXT NOT NULL CHECK (type IN ('A', 'AAAA', 'CNAME')),
    value TEXT NOT NULL,
    UNIQUE (name, type, value)
);

-- The sites: a name, its DNS record, proxied to an upstream.
CREATE TABLE sites (
    name                  TEXT    PRIMARY KEY,
    upstream              TEXT    NOT NULL,
    certificate           TEXT    NOT NULL DEFAULT '', -- a certificate of config.yaml; '' is plain HTTP
    websocket_upstream    TEXT    NOT NULL DEFAULT '',
    tls_insecure_upstream INTEGER NOT NULL DEFAULT 0 CHECK (tls_insecure_upstream IN (0, 1)),
    short_name            INTEGER NOT NULL DEFAULT 0 CHECK (short_name IN (0, 1))
);
