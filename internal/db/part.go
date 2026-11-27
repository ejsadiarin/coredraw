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

// Import keeps every board's id: one the owner has is skipped, one another
// owner holds fails the import (coregateway ADR-0008).
func (s *PartStore) Import(ctx context.Context, owner uuid.UUID, boards []export.Board, dryRun bool) (export.Count, []export.Problem, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return export.Count{}, nil, err
	}
	defer tx.Rollback(ctx)
	q := dbgen.New(tx)

	ids := make([]uuid.UUID, 0, len(boards))
	for _, b := range boards {
		ids = append(ids, b.ID)
	}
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
