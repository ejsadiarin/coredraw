// Package export is coredraw's draw part of the official export
// (coregateway ADR-0008): the owner's boards, each saved whole.
package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coredraw/internal/auth"
	"github.com/ejsadiarin/coredraw/internal/helper"
)

const (
	PartName    = "draw"
	PartFormat  = "coregateway.draw"
	PartVersion = 1
	PartSchema  = "https://raw.githubusercontent.com/ejsadiarin/coredraw/main/schemas/draw.v1.json"

	StatusImported = "imported"
	StatusFailed   = "failed"

	// MaxImportBytes caps an import body.
	MaxImportBytes = 25 << 20
)

// ErrUnreadable is a file that is not a draw part this service can read.
var ErrUnreadable = errors.New("not a readable draw part")

type Part struct {
	Schema     string     `json:"$schema"`
	Format     string     `json:"format"`
	Version    int        `json:"version"`
	ExportedAt time.Time  `json:"exported_at"`
	Source     PartSource `json:"source"`
	Data       Data       `json:"data"`
}

type PartSource struct {
	Service string `json:"service"`
}

type Data struct {
	Boards []Board `json:"boards"`
}

// Board is a whiteboard saved whole: its canvas snapshot (with the
// snapshot format's own version) and its side doc in Markdown.
type Board struct {
	ID              uuid.UUID       `json:"id"`
	Title           string          `json:"title"`
	Snapshot        json.RawMessage `json:"snapshot"`
	SnapshotVersion int32           `json:"snapshot_version"`
	Doc             string          `json:"doc"`
	CreatedAt       *time.Time      `json:"created_at,omitempty"`
	UpdatedAt       *time.Time      `json:"updated_at,omitempty"`
}

// Result is the shared part result. A failed import wrote nothing.
type Result struct {
	Part    string            `json:"part"`
	Format  string            `json:"format"`
	Version int               `json:"version"`
	DryRun  bool              `json:"dry_run"`
	Status  string            `json:"status"`
	Counts  map[string]*Count `json:"counts"`
	Errors  []Problem         `json:"errors"`
}

type Count struct {
	Created int `json:"created"`
	Skipped int `json:"skipped"`
}

type Problem struct {
	Entity string     `json:"entity"`
	ID     *uuid.UUID `json:"id,omitempty"`
	Reason string     `json:"reason"`
}

// Store exports and imports one owner's boards.
type Store interface {
	Export(ctx context.Context, owner uuid.UUID) (Data, error)
	// Import writes boards in one transaction, all or nothing, rolled back
	// on a dry run. Problems are the file's; the error is the store's.
	Import(ctx context.Context, owner uuid.UUID, boards []Board, dryRun bool) (Count, []Problem, error)
}

// ReadPart reads a draw part and returns its data with its version.
func ReadPart(raw []byte) (*Data, int, error) {
	var top struct {
		Format  string          `json:"format"`
		Version int             `json:"version"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if top.Format != PartFormat {
		return nil, 0, fmt.Errorf("%w: format %q is not %s", ErrUnreadable, top.Format, PartFormat)
	}
	if top.Version < 1 || top.Version > PartVersion {
		return nil, 0, fmt.Errorf("%w: version %d is not supported (this service reads up to %d)", ErrUnreadable, top.Version, PartVersion)
	}
	var data Data
	if err := json.Unmarshal(top.Data, &data); err != nil {
		return nil, 0, fmt.Errorf("%w: data: %v", ErrUnreadable, err)
	}
	return &data, top.Version, nil
}

// DeriveID is the id a board copied from another account gets in the
// owner's: a name-based UUID (version 5) of the original id in the owner's
// namespace, derived as every service derives it (coregateway ADR-0008).
func DeriveID(owner, id uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(owner, id[:])
}

// Check refuses boards with a missing or repeated id, no title, or a
// snapshot that isn't a JSON object.
func Check(boards []Board) []Problem {
	seen := map[uuid.UUID]bool{}
	for _, b := range boards {
		id := b.ID
		reason := ""
		switch {
		case b.ID == uuid.Nil:
			reason = "id is missing"
		case seen[b.ID]:
			reason = "id appears more than once in the file"
		case b.Title == "":
			reason = "title is empty"
		case len(b.Snapshot) == 0 || b.Snapshot[0] != '{':
			reason = "snapshot is not a JSON object"
		}
		if reason != "" {
			return []Problem{{Entity: "board", ID: &id, Reason: reason}}
		}
		seen[b.ID] = true
	}
	return nil
}

type Handler struct {
	Store Store
	Now   func() time.Time
}

// Mount serves GET /export and POST /import[?dry_run=true].
func (h *Handler) Mount(r chi.Router) {
	r.Get("/export", h.export)
	r.Post("/import", h.importPart)
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	data, err := h.Store.Export(r.Context(), owner)
	if err != nil {
		slog.Error("export: failed", "error", err, "user_id", owner)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't export your boards")
		return
	}
	now := h.now()
	w.Header().Set("Content-Disposition", `attachment; filename="coregateway-draw-`+now.UTC().Format(time.DateOnly)+`.json"`)
	helper.RespondJSON(w, http.StatusOK, Part{Schema: PartSchema, Format: PartFormat, Version: PartVersion,
		ExportedAt: now.UTC().Truncate(time.Second), Source: PartSource{Service: "coredraw"}, Data: data})
}

// importPart loads a draw part into the caller's own boards. A file it
// can't read is a 400; a file it refuses is a 422 with the failed result.
func (h *Handler) importPart(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if auth.HasScope(r.Context(), "guest") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "the demo account can't import")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxImportBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, "import file is larger than 25 MB")
			return
		}
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	data, version, err := ReadPart(raw)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	dryRun := r.URL.Query().Get("dry_run") == "true"
	res := Result{Part: PartName, Format: PartFormat, Version: version, DryRun: dryRun, Status: StatusImported,
		Counts: map[string]*Count{"boards": {}}, Errors: []Problem{}}
	problems := Check(data.Boards)
	if problems == nil {
		var c Count
		if c, problems, err = h.Store.Import(r.Context(), owner, data.Boards, dryRun); err != nil {
			slog.Error("import: failed", "error", err, "user_id", owner)
			helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't import your boards")
			return
		}
		res.Counts["boards"] = &c
	}
	if len(problems) > 0 {
		res.Status, res.Errors, res.Counts["boards"] = StatusFailed, problems, &Count{}
		helper.RespondJSON(w, http.StatusUnprocessableEntity, res)
		return
	}
	helper.RespondJSON(w, http.StatusOK, res)
}
