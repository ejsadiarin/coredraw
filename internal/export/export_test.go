package export_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ejsadiarin/coredraw/internal/auth"
	"github.com/ejsadiarin/coredraw/internal/export"
)

type fakeStore struct {
	boards   []export.Board
	imported []export.Board
	dryRun   bool
}

func (f *fakeStore) Export(context.Context, uuid.UUID) (export.Data, error) {
	return export.Data{Boards: f.boards}, nil
}

func (f *fakeStore) Import(_ context.Context, _ uuid.UUID, boards []export.Board, dryRun bool) (export.Count, []export.Problem, error) {
	f.imported, f.dryRun = boards, dryRun
	return export.Count{Created: len(boards)}, nil, nil
}

func serve(t *testing.T, f *fakeStore, scopes []string, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	(&export.Handler{Store: f, Now: func() time.Time { return time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC) }}).Mount(r)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New(), scopes))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestDrawPartValidatesAndImportsBack(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := &fakeStore{boards: []export.Board{{ID: uuid.New(), Title: "network", Snapshot: json.RawMessage(`{"store":{}}`),
		SnapshotVersion: 2, Doc: "# notes", CreatedAt: &now, UpdatedAt: &now}}}
	rec := serve(t, f, nil, http.MethodGet, "/export", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), "coregateway-draw-2026-11-27.json") {
		t.Fatalf("status %d, headers %v", rec.Code, rec.Header())
	}

	raw, err := os.ReadFile("../../schemas/draw.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(export.PartSchema, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile(export.PartSchema)
	if err != nil {
		t.Fatal(err)
	}
	inst, _ := jsonschema.UnmarshalJSON(bytes.NewReader(rec.Body.Bytes()))
	if err := schema.Validate(inst); err != nil {
		t.Fatalf("export does not validate: %v\n%s", err, rec.Body)
	}

	imp := serve(t, f, nil, http.MethodPost, "/import?dry_run=true", rec.Body.String())
	if imp.Code != http.StatusOK || !f.dryRun || len(f.imported) != 1 || !strings.Contains(imp.Body.String(), `"status":"imported"`) {
		t.Fatalf("import: %d %s", imp.Code, imp.Body)
	}
}

func TestDrawImportRefusals(t *testing.T) {
	f := &fakeStore{}
	for body, want := range map[string]int{
		`nope`: http.StatusBadRequest,
		`{"format":"coregateway.kanban","version":1,"data":{}}`:                                                                       http.StatusBadRequest,
		`{"format":"coregateway.draw","version":2,"data":{}}`:                                                                         http.StatusBadRequest,
		`{"format":"coregateway.draw","version":1,"data":{"boards":[{"title":"x"}]}}`:                                                 http.StatusUnprocessableEntity,
		`{"format":"coregateway.draw","version":1,"data":{"boards":[{"id":"` + uuid.NewString() + `","title":"x","snapshot":"no"}]}}`: http.StatusUnprocessableEntity,
	} {
		if rec := serve(t, f, nil, http.MethodPost, "/import", body); rec.Code != want {
			t.Errorf("%s: status %d, want %d (%s)", body, rec.Code, want, rec.Body)
		}
	}
	if rec := serve(t, f, []string{"guest"}, http.MethodPost, "/import", `{"format":"coregateway.draw","version":1,"data":{"boards":[]}}`); rec.Code != http.StatusForbidden {
		t.Errorf("guest: status %d", rec.Code)
	}
}
