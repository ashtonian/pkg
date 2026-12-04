-- The one-struct alternative: sqlc's generated Device carries quarry's
-- tags through sqlc.yaml's overrides, and is the resource's type.

-- name: GetDevice :one
SELECT * FROM devices
WHERE tenant_id = $1 AND id = $2;
