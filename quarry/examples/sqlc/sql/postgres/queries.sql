-- The fixed queries sqlc owns: the audit trail quarry does not model, and
-- reports over it. Each names its tenant itself: quarry's scope holds
-- quarry's statements alone.

-- name: InsertAudit :exec
INSERT INTO device_audit (tenant_id, device_id, action, actor, at)
VALUES ($1, $2, $3, $4, $5);

-- name: AuditTrail :many
SELECT id, action, actor, at
FROM device_audit
WHERE tenant_id = $1 AND device_id = $2
ORDER BY id;

-- name: ActivityByActor :many
SELECT actor, count(*) AS changes, max(at)::timestamptz AS last_change
FROM device_audit
WHERE tenant_id = $1
GROUP BY actor
ORDER BY changes DESC, actor;

-- name: UnchangedDevices :many
SELECT d.*
FROM devices d
WHERE d.tenant_id = $1
  AND NOT EXISTS (
      SELECT 1 FROM device_audit a
      WHERE a.tenant_id = d.tenant_id AND a.device_id = d.id AND a.action = 'updated'
  )
ORDER BY d.id;
