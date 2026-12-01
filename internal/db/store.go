package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ejsadiarin/coredraw/internal/board"
	dbgen "github.com/ejsadiarin/coredraw/internal/db/sqlc"
)

// PgStore is the Postgres-backed board.Store. All scoping is enforced by
// the queries themselves (every statement filters on user_id).
type PgStore struct {
	q dbgen.Querier
}

var _ board.Store = (*PgStore)(nil)

// NewPgStore wraps generated queries. Pass sqlc.New(pool) in production,
// or any Querier implementation in tests.
func NewPgStore(q dbgen.Querier) *PgStore {
	return &PgStore{q: q}
}

func toBoard(m dbgen.Board) board.Board {
	return board.Board{
		ID:              m.ID,
		Title:           m.Title,
		Snapshot:        json.RawMessage(append([]byte(nil), m.Snapshot...)),
		SnapshotVersion: m.SnapshotVersion,
		Doc:             m.DocMd,
		Revision:        m.Revision,
		CreatedAt:       m.CreatedAt.Time,
		UpdatedAt:       m.UpdatedAt.Time,
		TitleEditedAt:   m.TitleEditedAt.Time,
		DocEditedAt:     m.DocEditedAt.Time,
		PreviewRevision: revisionOf(m.PreviewRevision),
	}
}

func revisionOf(r pgtype.Int8) *int64 {
	if !r.Valid {
		return nil
	}
	return &r.Int64
}

// editedAt is NULL when absent; the queries read NULL as now and cap the
// rest at now.
func editedAt(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

// CreateBoard inserts with ON CONFLICT DO NOTHING, so concurrent resends
// can't fail on the key; when the id was taken it reads the board back
// scoped to the owner, and finding none means another owner holds it.
func (s *PgStore) CreateBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, title string, at *time.Time) (board.Board, bool, error) {
	row, err := s.q.CreateBoard(ctx, dbgen.CreateBoardParams{
		ID:       id,
		UserID:   userID,
		Title:    title,
		EditedAt: editedAt(at),
	})
	if err == nil {
		return toBoard(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return board.Board{}, false, err
	}
	held, err := s.GetBoard(ctx, userID, id)
	if errors.Is(err, board.ErrNotFound) {
		return board.Board{}, false, board.ErrIDTaken
	}
	return held, false, err
}

func (s *PgStore) ListBoards(ctx context.Context, userID uuid.UUID, limit, offset int) ([]board.Board, error) {
	rows, err := s.q.ListBoards(ctx, dbgen.ListBoardsParams{
		UserID: userID,
		Limit:  int32(limit),
		Offset: int32(offset),
	})
	if err != nil {
		return nil, err
	}
	boards := make([]board.Board, 0, len(rows))
	for _, r := range rows {
		boards = append(boards, board.Board{
			ID:        r.ID,
			Title:     r.Title,
			Revision:  r.Revision,
			CreatedAt: r.CreatedAt.Time,
			UpdatedAt: r.UpdatedAt.Time,
			// The list carries which preview a board has, not the image.
			PreviewRevision: revisionOf(r.PreviewRevision),
		})
	}
	return boards, nil
}

func (s *PgStore) GetBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID) (board.Board, error) {
	row, err := s.q.GetBoard(ctx, dbgen.GetBoardParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return board.Board{}, board.ErrNotFound
		}
		return board.Board{}, err
	}
	return toBoard(row), nil
}

func (s *PgStore) SaveBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, snapshot []byte, version int32, doc string, revision int64, at *time.Time, preview *[]byte) (board.Board, error) {
	var png []byte
	if preview != nil {
		png = *preview
		if png == nil {
			png = []byte{}
		}
	}
	row, err := s.q.SaveBoard(ctx, dbgen.SaveBoardParams{
		ID:              id,
		UserID:          userID,
		Snapshot:        snapshot,
		SnapshotVersion: version,
		DocMd:           doc,
		Revision:        revision,
		EditedAt:        editedAt(at),
		SetPreview:      preview != nil,
		Preview:         png,
	})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return board.Board{}, err
		}
		// No row matched: either the board is missing for this user, or
		// the revision is stale. Disambiguate with a read.
		if _, getErr := s.GetBoard(ctx, userID, id); getErr != nil {
			return board.Board{}, getErr
		}
		return board.Board{}, board.ErrRevisionConflict
	}
	return toBoard(row), nil
}

// GetPreview reads a board's preview; a board missing, another user's or
// without one is ErrNotFound alike.
func (s *PgStore) GetPreview(ctx context.Context, userID uuid.UUID, id uuid.UUID) ([]byte, int64, error) {
	row, err := s.q.GetBoardPreview(ctx, dbgen.GetBoardPreviewParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, board.ErrNotFound
		}
		return nil, 0, err
	}
	return row.Preview, row.PreviewRevision.Int64, nil
}

// RenameBoard matches no row when the board is missing or its title was
// edited later; a read tells which, and the later title stands.
func (s *PgStore) RenameBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, title string, at *time.Time) (board.Board, error) {
	row, err := s.q.RenameBoard(ctx, dbgen.RenameBoardParams{ID: id, UserID: userID, Title: title, EditedAt: editedAt(at)})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return s.GetBoard(ctx, userID, id)
		}
		return board.Board{}, err
	}
	return toBoard(row), nil
}

func (s *PgStore) DeleteBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID) error {
	n, err := s.q.DeleteBoard(ctx, dbgen.DeleteBoardParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return board.ErrNotFound
	}
	return nil
}
