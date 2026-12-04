-- The devices quarry serves, and the audit trail sqlc writes beside them,
-- in the types SQLite stores quarry's values as: booleans as INTEGER,
-- timestamps as their canonical text.

CREATE TABLE devices (
    id         TEXT    PRIMARY KEY,
    tenant_id  TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    kind       TEXT    NOT NULL,
    firmware   TEXT    NOT NULL,
    online     INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    version    INTEGER NOT NULL
);

CREATE INDEX devices_tenant_created ON devices (tenant_id, created_at);

CREATE TABLE device_audit (
    id        INTEGER PRIMARY KEY,
    tenant_id TEXT    NOT NULL,
    device_id TEXT    NOT NULL,
    action    TEXT    NOT NULL CHECK (action IN ('registered', 'updated')),
    actor     TEXT    NOT NULL CHECK (actor <> ''),
    at        TEXT    NOT NULL
);

CREATE INDEX device_audit_device ON device_audit (tenant_id, device_id, id);
