package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/ejsadiarin/coredraw/internal/board"
	dbgen "github.com/ejsadiarin/coredraw/internal/db/sqlc"
)

var (
	integrationPool  *pgxpool.Pool
	integrationSetup sync.Once
	integrationErr   error
)

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	integrationSetup.Do(func() {
		integrationErr = setupIntegrationPool()
	})
	if integrationErr != nil {
		panic(integrationErr)
	}
	os.Exit(m.Run())
}

func setupIntegrationPool() error {
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:16-alpine",
		postgres.WithDatabase("coredb"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		return err
	}
	connStr, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return err
	}
	sqlDB, err := sql.Open("pgx", connStr)
	if err != nil {
		return err
	}
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if err := goose.Up(sqlDB, "migrations"); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		return err
	}
	if err := pool.Ping(ctx); err != nil {
		return err
	}
	integrationPool = pool
	return nil
}

func testStore(t *testing.T) *PgStore {
	t.Helper()
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	return NewPgStore(dbgen.New(integrationPool))
}

func TestPgStoreBoardRoundTrip_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	ctx := context.Background()
	store := testStore(t)
	userID := uuid.New()

	created, _, err := store.CreateBoard(ctx, userID, uuid.New(), "payments", nil)
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}
	if created.Revision != 1 || created.Title != "payments" {
		t.Errorf("created = %+v, want title/revision payments/1", created)
	}

	got, err := store.GetBoard(ctx, userID, created.ID)
	if err != nil {
		t.Fatalf("GetBoard: %v", err)
	}
	if string(got.Snapshot) != "{}" || got.Doc != "" || got.SnapshotVersion != 1 {
		t.Errorf("defaults = %q/%q/%d, want {}/\"\"/1", got.Snapshot, got.Doc, got.SnapshotVersion)
	}

	if _, err := store.GetBoard(ctx, uuid.New(), created.ID); err != board.ErrNotFound {
		t.Errorf("other user GetBoard: err = %v, want ErrNotFound", err)
	}
}

func TestPgStoreSaveRevisionGuard_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	ctx := context.Background()
	store := testStore(t)
	userID := uuid.New()

	created, _, err := store.CreateBoard(ctx, userID, uuid.New(), "ledger", nil)
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	snap := json.RawMessage(`{"store":{"v":2}}`)
	updated, err := store.SaveBoard(ctx, userID, created.ID, snap, 2, "# v2", created.Revision, nil, nil)
	if err != nil {
		t.Fatalf("SaveBoard: %v", err)
	}
	if updated.Revision != created.Revision+1 {
		t.Errorf("revision = %d, want %d", updated.Revision, created.Revision+1)
	}
	var gotSnap, wantSnap map[string]any
	if err := json.Unmarshal(updated.Snapshot, &gotSnap); err != nil {
		t.Fatalf("saved snapshot is not JSON: %v", err)
	}
	if err := json.Unmarshal(snap, &wantSnap); err != nil {
		t.Fatalf("fixture is not JSON: %v", err)
	}
	if fmt.Sprint(gotSnap) != fmt.Sprint(wantSnap) || updated.Doc != "# v2" || updated.SnapshotVersion != 2 {
		t.Errorf("payload not persisted: %s/%s/%d", updated.Snapshot, updated.Doc, updated.SnapshotVersion)
	}

	if _, err := store.SaveBoard(ctx, userID, created.ID, snap, 2, "# stale", created.Revision, nil, nil); err != board.ErrRevisionConflict {
		t.Errorf("stale save: err = %v, want ErrRevisionConflict", err)
	}

	if _, err := store.SaveBoard(ctx, userID, uuid.New(), snap, 2, "", 1, nil, nil); err != board.ErrNotFound {
		t.Errorf("missing save: err = %v, want ErrNotFound", err)
	}

	if _, err := store.SaveBoard(ctx, uuid.New(), created.ID, snap, 2, "", updated.Revision, nil, nil); err != board.ErrNotFound {
		t.Errorf("other-user save: err = %v, want ErrNotFound (indistinguishable from missing)", err)
	}
}

func TestPgStoreListRenameDelete_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	ctx := context.Background()
	store := testStore(t)
	userID := uuid.New()
	otherID := uuid.New()

	first, _, err := store.CreateBoard(ctx, userID, uuid.New(), "first", nil)
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}
	if _, _, err := store.CreateBoard(ctx, otherID, uuid.New(), "other", nil); err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	boards, err := store.ListBoards(ctx, userID, 50, 0)
	if err != nil {
		t.Fatalf("ListBoards: %v", err)
	}
	if len(boards) != 1 || boards[0].ID != first.ID {
		t.Errorf("list scoped = %d boards, want only the caller's one", len(boards))
	}

	renamed, err := store.RenameBoard(ctx, userID, first.ID, "renamed", nil)
	if err != nil {
		t.Fatalf("RenameBoard: %v", err)
	}
	if renamed.Title != "renamed" {
		t.Errorf("title = %q, want renamed", renamed.Title)
	}

	if err := store.DeleteBoard(ctx, userID, first.ID); err != nil {
		t.Fatalf("DeleteBoard: %v", err)
	}
	if _, err := store.GetBoard(ctx, userID, first.ID); err != board.ErrNotFound {
		t.Errorf("get after delete: err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteBoard(ctx, userID, first.ID); err != board.ErrNotFound {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}
}

// A create with the web's id keeps it; a resend returns the held board
// unchanged; another owner's id is ErrIDTaken; the nil-edited create's edit
// times are now.
func TestPgStoreCreateWithID_Integration(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	owner, other := uuid.New(), uuid.New()
	id := uuid.New()
	editedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)

	b, created, err := store.CreateBoard(ctx, owner, id, "offline", &editedAt)
	if err != nil || !created {
		t.Fatalf("CreateBoard: created=%v err=%v", created, err)
	}
	if b.ID != id || b.Title != "offline" {
		t.Errorf("created = %+v, want id %v title offline", b, id)
	}
	if !b.TitleEditedAt.Equal(editedAt) || !b.DocEditedAt.Equal(editedAt) {
		t.Errorf("edit times = %v/%v, want %v", b.TitleEditedAt, b.DocEditedAt, editedAt)
	}
	if _, err := store.RenameBoard(ctx, owner, id, "renamed", nil); err != nil {
		t.Fatal(err)
	}

	again, created, err := store.CreateBoard(ctx, owner, id, "resent", nil)
	if err != nil || created {
		t.Fatalf("resend: created=%v err=%v, want held board", created, err)
	}
	if again.Title != "renamed" {
		t.Errorf("resend title = %q, want the held board unchanged (renamed)", again.Title)
	}

	if _, _, err := store.CreateBoard(ctx, other, id, "theirs", nil); !errors.Is(err, board.ErrIDTaken) {
		t.Errorf("other owner: err = %v, want ErrIDTaken", err)
	}
	if got, err := store.GetBoard(ctx, owner, id); err != nil || got.Title != "renamed" {
		t.Errorf("after other owner's create: %+v, %v", got, err)
	}

	future := time.Now().Add(24 * time.Hour)
	before := time.Now().Add(-time.Second)
	capped, _, err := store.CreateBoard(ctx, owner, uuid.New(), "fast clock", &future)
	if err != nil {
		t.Fatal(err)
	}
	if capped.TitleEditedAt.After(time.Now().Add(time.Second)) || capped.TitleEditedAt.Before(before) {
		t.Errorf("future edit time stored as %v, want capped at now", capped.TitleEditedAt)
	}
}

// Many resends of one create race: one creates, the rest get the board.
func TestPgStoreCreateWithIDConcurrent_Integration(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	owner, id := uuid.New(), uuid.New()
	var wg sync.WaitGroup
	var mu sync.Mutex
	creates := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, created, err := store.CreateBoard(ctx, owner, id, "race", nil)
			if err != nil {
				t.Errorf("CreateBoard: %v", err)
			}
			if created {
				mu.Lock()
				creates++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if creates != 1 {
		t.Errorf("creates = %d, want exactly 1", creates)
	}
}

// The doc applies only when the save's edit time is at or after the stored
// one; the snapshot applies whenever the revision matches; a rename that is
// older than the stored title is dropped; a save or rename to a deleted
// board is ErrNotFound.
func TestPgStoreEditTimes_Integration(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	owner := uuid.New()
	t0 := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	b, _, err := store.CreateBoard(ctx, owner, uuid.New(), "first", at(0))
	if err != nil {
		t.Fatal(err)
	}

	b, err = store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{"v":1}`), 2, "laptop", b.Revision, at(10*time.Minute), nil)
	if err != nil || b.Doc != "laptop" {
		t.Fatalf("newer save: doc=%q err=%v", b.Doc, err)
	}

	// The phone's older offline edit: its scene lands, its doc doesn't.
	b, err = store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{"v":2}`), 2, "phone", b.Revision, at(5*time.Minute), nil)
	if err != nil {
		t.Fatalf("older save: %v", err)
	}
	if b.Doc != "laptop" || string(b.Snapshot) != `{"v": 2}` || b.Revision != 3 {
		t.Errorf("older save = doc %q snap %s rev %d, want laptop/{\"v\": 2}/3", b.Doc, b.Snapshot, b.Revision)
	}
	if !b.DocEditedAt.Equal(t0.Add(10 * time.Minute)) {
		t.Errorf("doc edit time = %v, want kept at the newer one", b.DocEditedAt)
	}

	// Equal edit time: the incoming doc wins.
	b, err = store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{"v":3}`), 2, "tie", b.Revision, at(10*time.Minute), nil)
	if err != nil || b.Doc != "tie" {
		t.Errorf("tied save: doc=%q err=%v, want tie", b.Doc, err)
	}

	// No edit time counts as now, so it beats every earlier edit.
	b, err = store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{"v":4}`), 2, "now", b.Revision, nil, nil)
	if err != nil || b.Doc != "now" {
		t.Errorf("save without edit time: doc=%q err=%v, want now", b.Doc, err)
	}

	// A stale revision is still 409, whatever the edit time.
	if _, err := store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{}`), 2, "x", b.Revision-1, nil, nil); err != board.ErrRevisionConflict {
		t.Errorf("stale revision: err = %v, want ErrRevisionConflict", err)
	}

	r, err := store.RenameBoard(ctx, owner, b.ID, "laptop title", at(20*time.Minute))
	if err != nil || r.Title != "laptop title" {
		t.Fatalf("newer rename: %q, %v", r.Title, err)
	}
	prev := r
	r, err = store.RenameBoard(ctx, owner, b.ID, "phone title", at(15*time.Minute))
	if err != nil || r.Title != "laptop title" {
		t.Errorf("older rename: %q, %v, want laptop title kept", r.Title, err)
	}
	if !r.UpdatedAt.Equal(prev.UpdatedAt) || !r.TitleEditedAt.Equal(prev.TitleEditedAt) {
		t.Errorf("dropped rename touched the board: %v/%v, want %v/%v", r.UpdatedAt, r.TitleEditedAt, prev.UpdatedAt, prev.TitleEditedAt)
	}
	r, err = store.RenameBoard(ctx, owner, b.ID, "tie title", at(20*time.Minute))
	if err != nil || r.Title != "tie title" {
		t.Errorf("tied rename: %q, %v, want tie title", r.Title, err)
	}

	if err := store.DeleteBoard(ctx, owner, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveBoard(ctx, owner, b.ID, json.RawMessage(`{}`), 2, "x", b.Revision, nil, nil); err != board.ErrNotFound {
		t.Errorf("save to deleted: err = %v, want ErrNotFound", err)
	}
	if _, err := store.RenameBoard(ctx, owner, b.ID, "x", at(time.Hour)); err != board.ErrNotFound {
		t.Errorf("rename of deleted: err = %v, want ErrNotFound", err)
	}
	if _, err := store.RenameBoard(ctx, uuid.New(), r.ID, "x", nil); err != board.ErrNotFound {
		t.Errorf("rename by other owner: err = %v, want ErrNotFound", err)
	}
}

// A save may carry a preview: it is stored beside the board under the
// save's revision, a save without one keeps it, an empty one clears it,
// and it goes with the board (coredraw ADR-0002).
func TestPgStorePreview_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	ctx := context.Background()
	store := testStore(t)
	userID := uuid.New()
	snap := []byte(`{"elements":[]}`)

	b, _, err := store.CreateBoard(ctx, userID, uuid.New(), "sketch", nil)
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}
	if _, _, err := store.GetPreview(ctx, userID, b.ID); err != board.ErrNotFound {
		t.Errorf("new board's preview: err = %v, want ErrNotFound", err)
	}
	listed, _ := store.ListBoards(ctx, userID, 50, 0)
	if len(listed) != 1 || listed[0].PreviewRevision != nil {
		t.Fatalf("new board lists with preview_revision %v, want none", listed[0].PreviewRevision)
	}

	first := []byte("\x89PNG first")
	saved, err := store.SaveBoard(ctx, userID, b.ID, snap, 2, "", b.Revision, nil, &first)
	if err != nil {
		t.Fatalf("SaveBoard: %v", err)
	}
	png, rev, err := store.GetPreview(ctx, userID, b.ID)
	if err != nil || string(png) != string(first) || rev != saved.Revision {
		t.Errorf("preview = %q at %d (%v), want %q at %d", png, rev, err, first, saved.Revision)
	}
	if saved.PreviewRevision == nil || *saved.PreviewRevision != saved.Revision {
		t.Errorf("saved preview_revision = %v, want %d", saved.PreviewRevision, saved.Revision)
	}
	listed, _ = store.ListBoards(ctx, userID, 50, 0)
	if listed[0].PreviewRevision == nil || *listed[0].PreviewRevision != saved.Revision {
		t.Errorf("listed preview_revision = %v, want %d", listed[0].PreviewRevision, saved.Revision)
	}

	kept, err := store.SaveBoard(ctx, userID, b.ID, snap, 2, "", saved.Revision, nil, nil)
	if err != nil {
		t.Fatalf("SaveBoard without preview: %v", err)
	}
	if png, rev, _ := store.GetPreview(ctx, userID, b.ID); string(png) != string(first) || rev != saved.Revision {
		t.Errorf("after a save without one: preview = %q at %d, want the first kept", png, rev)
	}

	second := []byte("\x89PNG second")
	replaced, err := store.SaveBoard(ctx, userID, b.ID, snap, 2, "", kept.Revision, nil, &second)
	if err != nil {
		t.Fatalf("SaveBoard: %v", err)
	}
	if png, rev, _ := store.GetPreview(ctx, userID, b.ID); string(png) != string(second) || rev != replaced.Revision {
		t.Errorf("replaced preview = %q at %d, want %q at %d", png, rev, second, replaced.Revision)
	}

	if _, _, err := store.GetPreview(ctx, uuid.New(), b.ID); err != board.ErrNotFound {
		t.Errorf("another user's read: err = %v, want ErrNotFound", err)
	}

	empty := []byte{}
	cleared, err := store.SaveBoard(ctx, userID, b.ID, snap, 2, "", replaced.Revision, nil, &empty)
	if err != nil {
		t.Fatalf("SaveBoard clearing: %v", err)
	}
	if cleared.PreviewRevision != nil {
		t.Errorf("cleared preview_revision = %v, want none", cleared.PreviewRevision)
	}
	if _, _, err := store.GetPreview(ctx, userID, b.ID); err != board.ErrNotFound {
		t.Errorf("cleared preview: err = %v, want ErrNotFound", err)
	}

	if _, err := store.SaveBoard(ctx, userID, b.ID, snap, 2, "", cleared.Revision, nil, &first); err != nil {
		t.Fatalf("SaveBoard: %v", err)
	}
	if err := store.DeleteBoard(ctx, userID, b.ID); err != nil {
		t.Fatalf("DeleteBoard: %v", err)
	}
	if _, _, err := store.GetPreview(ctx, userID, b.ID); err != board.ErrNotFound {
		t.Errorf("deleted board's preview: err = %v, want ErrNotFound", err)
	}
}
