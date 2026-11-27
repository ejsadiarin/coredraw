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
// export skips everything; another owner's id fails it and writes nothing;
// a dry run writes nothing.
func TestPartStoreRoundTrip_Integration(t *testing.T) {
	ctx := context.Background()
	s := partStore(t)
	store := testStore(t)
	source, target := uuid.New(), uuid.New()

	b, err := store.CreateBoard(ctx, source, "network")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveBoard(ctx, source, b.ID, json.RawMessage(`{"store":{"shape":1}}`), 2, "# notes", b.Revision); err != nil {
		t.Fatal(err)
	}
	data, err := s.Export(ctx, source)
	if err != nil || len(data.Boards) != 1 {
		t.Fatalf("export: %+v, %v", data, err)
	}

	c, problems, err := s.Import(ctx, source, data.Boards, false)
	if err != nil || problems != nil || c != (export.Count{Skipped: 1}) {
		t.Fatalf("reimport: %+v %+v %v", c, problems, err)
	}

	if _, problems, _ := s.Import(ctx, target, data.Boards, false); len(problems) != 1 || problems[0].Reason != "id belongs to another user" {
		t.Fatalf("foreign: %+v", problems)
	}

	if err := store.DeleteBoard(ctx, source, b.ID); err != nil {
		t.Fatal(err)
	}
	if c, _, err := s.Import(ctx, target, data.Boards, true); err != nil || c.Created != 1 {
		t.Fatalf("dry run: %+v %v", c, err)
	}
	if again, _ := s.Export(ctx, target); len(again.Boards) != 0 {
		t.Fatalf("a dry run wrote %d boards", len(again.Boards))
	}
	if c, _, err := s.Import(ctx, target, data.Boards, false); err != nil || c.Created != 1 {
		t.Fatalf("import: %+v %v", c, err)
	}
	got, err := store.GetBoard(ctx, target, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "network" || got.Doc != "# notes" || got.SnapshotVersion != 2 || string(got.Snapshot) != `{"store": {"shape": 1}}` {
		t.Errorf("board = %+v", got)
	}
}
