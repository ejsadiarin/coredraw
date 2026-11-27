package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coredraw/internal/db/sqlc"
	"github.com/ejsadiarin/coredraw/internal/export"
)

// PartStore is the Postgres-backed export.Store.
type PartStore struct {
	Pool *pgxpool.Pool
}

var _ export.Store = (*PartStore)(nil)

func (s *PartStore) Export(ctx context.Context, owner uuid.UUID) (export.Data, error) {
	rows, err := dbgen.New(s.Pool).PartBoards(ctx, owner)
	if err != nil {
		return export.Data{}, err
	}
	data := export.Data{Boards: make([]export.Board, 0, len(rows))}
	for _, b := range rows {
		data.Boards = append(data.Boards, export.Board{ID: b.ID, Title: b.Title,
			Snapshot: append([]byte(nil), b.Snapshot...), SnapshotVersion: b.SnapshotVersion, Doc: b.DocMd,
			CreatedAt: stamp(b.CreatedAt), UpdatedAt: stamp(b.UpdatedAt)})
	}
	return data, nil
}

// Import keeps every board's id, unless the file is another account's:
// then every board gets the id export.DeriveID gives it for this owner (see
// adopt). A board the owner has is skipped (coregateway ADR-0008).
func (s *PartStore) Import(ctx context.Context, owner uuid.UUID, boards []export.Board, dryRun bool) (export.Count, []export.Problem, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return export.Count{}, nil, err
	}
	defer tx.Rollback(ctx)
	q := dbgen.New(tx)

	if boards, err = adopt(ctx, q, owner, boards); err != nil {
		return export.Count{}, nil, err
	}
	ids := make([]uuid.UUID, 0, len(boards))
	for _, b := range boards {
		ids = append(ids, b.ID)
	}
	// After adopt only a derived id could be another owner's, which no real
	// file reaches.
	foreign, err := q.PartForeignBoards(ctx, dbgen.PartForeignBoardsParams{Ids: ids, UserID: owner})
	if err != nil {
		return export.Count{}, nil, err
	}
	if len(foreign) > 0 {
		var problems []export.Problem
		for _, id := range foreign {
			id := id
			problems = append(problems, export.Problem{Entity: "board", ID: &id, Reason: "id belongs to another user"})
		}
		return export.Count{}, problems, nil
	}

	var c export.Count
	for _, b := range boards {
		n, err := q.PartImportBoard(ctx, dbgen.PartImportBoardParams{ID: b.ID, UserID: owner, Title: b.Title,
			Snapshot: b.Snapshot, SnapshotVersion: max(b.SnapshotVersion, 1), DocMd: b.Doc,
			CreatedAt: ts(b.CreatedAt), UpdatedAt: ts(b.UpdatedAt)})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")) {
				id := b.ID
				return export.Count{}, []export.Problem{{Entity: "board", ID: &id, Reason: pgErr.Message}}, nil
			}
			return export.Count{}, nil, err
		}
		if n > 0 {
			c.Created++
		} else {
			c.Skipped++
		}
	}
	if dryRun {
		return c, nil, nil
	}
	return c, nil, tx.Commit(ctx)
}

// adopt decides whether the boards are a copy of another account's and, if
// so, gives each the id derived for this owner. They are a copy when any id
// is held by another account, or when the owner already holds any derived
// id (an earlier copy). Otherwise the ids are kept, so restoring into the
// same account is unchanged.
func adopt(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, boards []export.Board) ([]export.Board, error) {
	if len(boards) == 0 {
		return boards, nil
	}
	ids := make([]uuid.UUID, len(boards))
	derived := make([]uuid.UUID, len(boards))
	for i, b := range boards {
		ids[i], derived[i] = b.ID, export.DeriveID(owner, b.ID)
	}
	foreign, err := q.PartForeignBoards(ctx, dbgen.PartForeignBoardsParams{Ids: ids, UserID: owner})
	if err != nil {
		return nil, err
	}
	if len(foreign) == 0 {
		copied, err := q.PartOwnBoards(ctx, dbgen.PartOwnBoardsParams{Ids: derived, UserID: owner})
		if err != nil {
			return nil, err
		}
		if len(copied) == 0 {
			return boards, nil
		}
	}
	out := make([]export.Board, len(boards))
	for i, b := range boards {
		b.ID = derived[i]
		out[i] = b
	}
	return out, nil
}

func stamp(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func ts(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}
