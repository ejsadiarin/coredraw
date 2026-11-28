-- Edit times: a write's device time, now when absent, capped at now:
-- LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now()).
-- The title and doc apply only when it is at or after their stored edit
-- time (ADR-0001).

-- name: CreateBoard :one
-- No row means the id is taken; the caller reads it back scoped to the
-- owner to tell a resend from another owner's board.
INSERT INTO boards (id, user_id, title, title_edited_at, doc_edited_at)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(title),
        LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now()),
        LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now()))
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: ListBoards :many
SELECT id, title, revision, created_at, updated_at
FROM boards
WHERE user_id = $1
ORDER BY updated_at DESC
LIMIT $2 OFFSET $3;

-- name: GetBoard :one
SELECT *
FROM boards
WHERE id = $1 AND user_id = $2;

-- name: SaveBoard :one
-- The snapshot is guarded by revision alone; the doc also by its edit time.
UPDATE boards
SET snapshot = sqlc.arg(snapshot)::jsonb,
    snapshot_version = sqlc.arg(snapshot_version),
    doc_md = CASE WHEN LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now()) >= doc_edited_at
                  THEN sqlc.arg(doc_md) ELSE doc_md END,
    doc_edited_at = GREATEST(doc_edited_at, LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now())),
    revision = revision + 1,
    updated_at = now()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revision = sqlc.arg(revision)
RETURNING *;

-- name: RenameBoard :one
-- No row means missing, or a title edited after this one.
UPDATE boards
SET title = sqlc.arg(title),
    title_edited_at = LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now()),
    updated_at = now()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND title_edited_at <= LEAST(COALESCE(sqlc.narg(edited_at)::timestamptz, now()), now())
RETURNING *;

-- name: DeleteBoard :execrows
DELETE FROM boards
WHERE id = $1 AND user_id = $2;
