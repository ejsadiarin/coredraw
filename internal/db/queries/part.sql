-- The draw part of an export (coregateway ADR-0008). Import keeps each
-- board's id, or gives every board one derived from the owner when the file
-- is another account's: a board the owner already has is skipped.

-- name: PartBoards :many
-- Previews are left out: an imported board gets one at its next save
-- (ADR-0002).
SELECT id, title, snapshot, snapshot_version, doc_md, created_at, updated_at
FROM boards WHERE user_id = $1 ORDER BY created_at, id;

-- name: PartForeignBoards :many
SELECT id FROM boards WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND user_id <> sqlc.arg(user_id)::uuid;

-- name: PartOwnBoards :many
SELECT id FROM boards WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND user_id = sqlc.arg(user_id)::uuid;

-- An imported board's title and doc were last edited when it was last
-- updated, capped at now.
-- name: PartImportBoard :execrows
INSERT INTO boards (id, user_id, title, snapshot, snapshot_version, doc_md, created_at, updated_at,
                    title_edited_at, doc_edited_at)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(title), sqlc.arg(snapshot)::jsonb, sqlc.arg(snapshot_version),
        sqlc.arg(doc_md), COALESCE(sqlc.narg(created_at)::timestamptz, now()),
        COALESCE(sqlc.narg(updated_at)::timestamptz, now()),
        LEAST(COALESCE(sqlc.narg(updated_at)::timestamptz, now()), now()),
        LEAST(COALESCE(sqlc.narg(updated_at)::timestamptz, now()), now()))
ON CONFLICT (id) DO NOTHING;
