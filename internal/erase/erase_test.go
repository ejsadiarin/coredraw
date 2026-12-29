package erase

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/ejsadiarin/coredraw/internal/auth"
)

// fingerprint is every row of every table, so it changes with any row.
func fingerprint(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND table_name <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range names {
		var all string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(x::text, E'\n' ORDER BY x::text), '') FROM `+name+` x`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		out[name] = all
	}
	return out
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// Every table that names a user is on a list here, so one added later can't
// be forgotten when a user is deleted.
func TestEveryTableWithAUserIsListed(t *testing.T) {
	pool := testDB(t)
	rows, err := pool.Query(context.Background(), `SELECT DISTINCT c.table_name FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE' AND c.column_name IN ('owner_id', 'user_id') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	inSchema, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	listed := slices.Clone(tables)
	slices.Sort(listed)
	if !slices.Equal(inSchema, listed) {
		t.Errorf("tables naming a user: %v\nlisted in erase.go:      %v", inSchema, listed)
	}
}

func erase(t *testing.T, pool *pgxpool.Pool, ctx context.Context) int {
	t.Helper()
	rec := httptest.NewRecorder()
	(&Handler{Pool: pool}).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/", nil).WithContext(ctx))
	return rec.Code
}

func TestErasingAUserLeavesNothingOfThemAndEverythingElse(t *testing.T) {
	pool := testDB(t)
	gone, stays := uuid.New(), uuid.New()
	seed(t, pool, stays)
	before := fingerprint(t, pool)
	seed(t, pool, gone)
	for name, was := range before {
		if fingerprint(t, pool)[name] == was {
			t.Errorf("the test puts nothing in %s, so it can't show it is erased", name)
		}
	}

	if code := erase(t, pool, auth.WithUserID(context.Background(), gone, []string{Scope})); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	after := fingerprint(t, pool)
	for name, was := range before {
		if after[name] != was {
			t.Errorf("%s isn't as it was before the erased user:\nwas  %s\nis   %s", name, was, after[name])
		}
	}
	if code := erase(t, pool, auth.WithUserID(context.Background(), gone, []string{Scope})); code != http.StatusNoContent {
		t.Errorf("a second time: status = %d", code)
	}
}

func TestOnlyTheGatewayErases(t *testing.T) {
	pool := testDB(t)
	owner, other := uuid.New(), uuid.New()
	seed(t, pool, owner)
	before := fingerprint(t, pool)
	for name, ctx := range map[string]context.Context{
		"nobody":                  context.Background(),
		"the user's own session":  auth.WithUserID(context.Background(), owner, nil),
		"an admin":                auth.WithUserID(context.Background(), owner, []string{"admin"}),
		"acting for another user": auth.WithActAs(auth.WithUserID(context.Background(), other, []string{Scope}), owner),
	} {
		if code := erase(t, pool, ctx); code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403", name, code)
		}
	}
	for name, now := range fingerprint(t, pool) {
		if now != before[name] {
			t.Errorf("%s changed", name)
		}
	}
}

func seed(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) {
	t.Helper()
	exec(t, pool, `INSERT INTO boards (id, user_id, title) VALUES ($1, $2, 'Sketch')`, uuid.New(), owner)
}

// testDB is a fresh Postgres with the migrations applied.
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("docker-backed integration test")
	}
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:18-alpine",
		postgres.WithDatabase("coredb"), postgres.WithUsername("postgres"), postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(90*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(conn, "../db/migrations"); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
