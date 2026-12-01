-- A board's preview: a small PNG the web renders and sends with a save,
-- kept under the revision of that save (ADR-0002). Boards saved before
-- have none until their next save.
-- +goose Up
ALTER TABLE boards
    ADD COLUMN IF NOT EXISTS preview BYTEA,
    ADD COLUMN IF NOT EXISTS preview_revision BIGINT;

-- +goose Down
ALTER TABLE boards
    DROP COLUMN IF EXISTS preview,
    DROP COLUMN IF EXISTS preview_revision;
