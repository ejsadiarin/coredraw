package db

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coredraw/internal/export"
)

func partStore(t *testing.T) *PartStore {
	t.Helper()
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	return &PartStore{Pool: integrationPool}
}

// Boards come back with the same ids, snapshot and doc; importing your own
// export skips everything; another account's file is copied under derived
// ids, once, even after the source deletes it; into an account where the
// ids are free they are kept; a dry run writes nothing.
func TestPartStoreRoundTrip_Integration(t *testing.T) {
	ctx := context.Background()
	s := partStore(t)
	store := testStore(t)
	source, target, fresh := uuid.New(), uuid.New(), uuid.New()

	b, _, err := store.CreateBoard(ctx, source, uuid.New(), "network", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveBoard(ctx, source, b.ID, json.RawMessage(`{"store":{"shape":1}}`), 2, "# notes", b.Revision, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := s.Export(ctx, source)
	if err != nil || len(data.Boards) != 1 {
		t.Fatalf("export: %+v, %v", data, err)
	}
	same := func(owner, id uuid.UUID) {
		t.Helper()
		got, err := store.GetBoard(ctx, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Title != "network" || got.Doc != "# notes" || got.SnapshotVersion != 2 || string(got.Snapshot) != `{"store": {"shape": 1}}` {
			t.Errorf("board = %+v", got)
		}
	}

	c, problems, err := s.Import(ctx, source, data.Boards, false)
	if err != nil || problems != nil || c != (export.Count{Skipped: 1}) {
		t.Fatalf("reimport: %+v %+v %v", c, problems, err)
	}

	if c, problems, err := s.Import(ctx, target, data.Boards, false); err != nil || problems != nil || c != (export.Count{Created: 1}) {
		t.Fatalf("copy: %+v %+v %v", c, problems, err)
	}
	same(target, export.DeriveID(target, b.ID))
	same(source, b.ID)
	// A copied board's title and doc were last edited when it was updated.
	if got, err := store.GetBoard(ctx, target, export.DeriveID(target, b.ID)); err != nil {
		t.Fatal(err)
	} else if want := data.Boards[0].UpdatedAt; want == nil || !got.TitleEditedAt.Equal(*want) || !got.DocEditedAt.Equal(*want) {
		t.Errorf("edit times = %v/%v, want the board's updated_at %v", got.TitleEditedAt, got.DocEditedAt, want)
	}

	if err := store.DeleteBoard(ctx, source, b.ID); err != nil {
		t.Fatal(err)
	}
	if c, _, err := s.Import(ctx, target, data.Boards, false); err != nil || c != (export.Count{Skipped: 1}) {
		t.Fatalf("copy again after the source deleted it: %+v %v", c, err)
	}

	if c, _, err := s.Import(ctx, fresh, data.Boards, true); err != nil || c.Created != 1 {
		t.Fatalf("dry run: %+v %v", c, err)
	}
	if again, _ := s.Export(ctx, fresh); len(again.Boards) != 0 {
		t.Fatalf("a dry run wrote %d boards", len(again.Boards))
	}
	if c, _, err := s.Import(ctx, fresh, data.Boards, false); err != nil || c.Created != 1 {
		t.Fatalf("import: %+v %v", c, err)
	}
	same(fresh, b.ID)
}
