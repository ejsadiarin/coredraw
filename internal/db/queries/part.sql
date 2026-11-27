-- The draw part of an export (coregateway ADR-0008). Import keeps each
-- board's id: a board the owner already has is skipped, and an id another
-- owner holds fails the import.

-- name: PartBoards :many
SELECT * FROM boards WHERE user_id = $1 ORDER BY created_at, id;

-- name: PartForeignBoards :many
SELECT id FROM boards WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND user_id <> sqlc.arg(user_id)::uuid;

-- name: PartImportBoard :execrows
INSERT INTO boards (id, user_id, title, snapshot, snapshot_version, doc_md, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(title), sqlc.arg(snapshot)::jsonb, sqlc.arg(snapshot_version),
        sqlc.arg(doc_md), COALESCE(sqlc.narg(created_at)::timestamptz, now()),
        COALESCE(sqlc.narg(updated_at)::timestamptz, now()))
ON CONFLICT (id) DO NOTHING;
