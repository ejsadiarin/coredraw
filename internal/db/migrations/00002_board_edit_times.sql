-- Title and doc each keep an edit time, so a save applies each only when
-- it is newer (ADR-0001). Existing boards take their last update.
-- +goose Up
ALTER TABLE boards
    ADD COLUMN IF NOT EXISTS title_edited_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS doc_edited_at TIMESTAMPTZ NOT NULL DEFAULT now();
UPDATE boards SET title_edited_at = updated_at, doc_edited_at = updated_at;

-- +goose Down
ALTER TABLE boards
    DROP COLUMN IF EXISTS title_edited_at,
    DROP COLUMN IF EXISTS doc_edited_at;
