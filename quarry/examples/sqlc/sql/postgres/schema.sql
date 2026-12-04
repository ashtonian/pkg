-- The devices quarry serves, and the audit trail sqlc writes beside them.

CREATE TABLE devices (
    id         text        PRIMARY KEY,
    tenant_id  text        NOT NULL,
    name       text        NOT NULL,
    kind       text        NOT NULL,
    firmware   text        NOT NULL,
    online     boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL,
    version    bigint      NOT NULL
);

CREATE INDEX devices_tenant_created ON devices (tenant_id, created_at);

CREATE TABLE device_audit (
    id        bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text        NOT NULL,
    device_id text        NOT NULL,
    action    text        NOT NULL CHECK (action IN ('registered', 'updated')),
    actor     text        NOT NULL CHECK (actor <> ''),
    at        timestamptz NOT NULL
);

CREATE INDEX device_audit_device ON device_audit (tenant_id, device_id, id);
