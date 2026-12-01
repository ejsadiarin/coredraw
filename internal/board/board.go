package board

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coredraw/internal/helper"
)

// ErrNotFound is returned when a board does not exist for the calling user.
// Callers must not distinguish "missing" from "belongs to someone else".
var ErrNotFound = errors.New("board not found")

// ErrRevisionConflict is returned when a save carries a stale revision.
var ErrRevisionConflict = errors.New("stale board revision")

// ErrIDTaken is returned when a create's id belongs to another user. The
// response must reveal nothing about that board.
var ErrIDTaken = errors.New("board id taken")

// MaxPreviewBytes caps a board's preview: a small thumbnail, never the
// drawing at full size (ADR-0002).
const MaxPreviewBytes = 256 << 10

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// Board is a diagram canvas plus its side doc: the unit coredraw saves
// and syncs.
type Board struct {
	ID              uuid.UUID       `json:"id"`
	Title           string          `json:"title"`
	Snapshot        json.RawMessage `json:"snapshot"`
	SnapshotVersion int32           `json:"snapshot_version"`
	Doc             string          `json:"doc"`
	Revision        int64           `json:"revision"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	// TitleEditedAt and DocEditedAt are when the stored title and doc were
	// edited, by the editing device's clock capped at coredraw's now. A
	// write applies each only when its edit time is no older (ADR-0001).
	TitleEditedAt time.Time `json:"title_edited_at"`
	DocEditedAt   time.Time `json:"doc_edited_at"`
	// PreviewRevision is the revision whose save brought the board's
	// preview, or nil when it has none (ADR-0002).
	PreviewRevision *int64 `json:"preview_revision"`
}

// BoardSummary is the list-view shape: identity and freshness, no payload.
type BoardSummary struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// PreviewRevision names the board's preview, read at
	// /boards/{id}/preview; nil when it has none.
	PreviewRevision *int64 `json:"preview_revision"`
}

func summarize(b Board) BoardSummary {
	return BoardSummary{
		ID:              b.ID,
		Title:           b.Title,
		Revision:        b.Revision,
		CreatedAt:       b.CreatedAt,
		UpdatedAt:       b.UpdatedAt,
		PreviewRevision: b.PreviewRevision,
	}
}

// Store is the persistence seam for boards. Every method is implicitly
// scoped to the given user.
//
// editedAt is the write's device time; nil means now, and a later one is
// capped at now. The title and doc apply only when editedAt is at or after
// their stored edit time; the snapshot is guarded by revision alone.
//
// A save's preview, when not nil, replaces the board's under the save's
// revision, and an empty one clears it; nil keeps the stored one.
type Store interface {
	// CreateBoard inserts a board under id. When the user already holds id
	// it returns that board unchanged with created false; when another
	// user does it returns ErrIDTaken.
	CreateBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, title string, editedAt *time.Time) (b Board, created bool, err error)
	ListBoards(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Board, error)
	GetBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID) (Board, error)
	SaveBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, snapshot []byte, version int32, doc string, revision int64, editedAt *time.Time, preview *[]byte) (Board, error)
	// GetPreview returns a board's preview and the revision it was saved
	// at; ErrNotFound when the board is missing or has none.
	GetPreview(ctx context.Context, userID uuid.UUID, id uuid.UUID) (png []byte, revision int64, err error)
	// RenameBoard returns the board unchanged when its title was edited
	// after editedAt.
	RenameBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID, title string, editedAt *time.Time) (Board, error)
	DeleteBoard(ctx context.Context, userID uuid.UUID, id uuid.UUID) error
}

// Handler serves the boards API. Mount it under the versioned API group.
type Handler struct {
	Store Store
}

// Mount registers the boards routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/", h.create)
	r.Get("/{id}", h.get)
	r.Get("/{id}/preview", h.preview)
	r.Put("/{id}", h.save)
	r.Patch("/{id}", h.rename)
	r.Delete("/{id}", h.remove)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	limit := helper.ParseQueryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	offset := helper.ParseQueryInt(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	boards, err := h.Store.ListBoards(r.Context(), userID, limit, offset)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to list boards")
		return
	}
	summaries := make([]BoardSummary, 0, len(boards))
	for _, b := range boards {
		summaries = append(summaries, summarize(b))
	}
	helper.RespondJSON(w, http.StatusOK, summaries)
}

type createRequest struct {
	// ID is the web's id for the board (coregateway ADR-0009); absent, one
	// is picked here.
	ID       *string    `json:"id"`
	Title    string     `json:"title"`
	EditedAt *time.Time `json:"edited_at"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "title is required")
		return
	}
	id := uuid.New()
	if req.ID != nil {
		parsed, err := uuid.Parse(*req.ID)
		if err != nil || parsed == uuid.Nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "id must be a non-nil UUID")
			return
		}
		id = parsed
	}
	b, created, err := h.Store.CreateBoard(r.Context(), userID, id, req.Title, req.EditedAt)
	if err != nil {
		if errors.Is(err, ErrIDTaken) {
			helper.RespondErrorJSON(w, http.StatusConflict, "id already in use")
			return
		}
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to create board")
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	helper.RespondJSON(w, status, b)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := helper.ParseUUID(w, r, "id")
	if !ok {
		return
	}
	b, err := h.Store.GetBoard(r.Context(), userID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
			return
		}
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to fetch board")
		return
	}
	helper.RespondJSON(w, http.StatusOK, b)
}

// preview serves a board's preview PNG, tagged with the revision it was
// saved at.
func (h *Handler) preview(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := helper.ParseUUID(w, r, "id")
	if !ok {
		return
	}
	png, revision, err := h.Store.GetPreview(r.Context(), userID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			helper.RespondErrorJSON(w, http.StatusNotFound, "preview not found")
			return
		}
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to fetch preview")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", `"`+strconv.FormatInt(revision, 10)+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

type saveRequest struct {
	Snapshot        json.RawMessage `json:"snapshot"`
	SnapshotVersion int32           `json:"snapshot_version"`
	Doc             string          `json:"doc"`
	Revision        int64           `json:"revision"`
	EditedAt        *time.Time      `json:"edited_at"`
	// Preview is the drawing as a small PNG, in base64: absent or null
	// keeps the board's, empty clears it (ADR-0002).
	Preview *string `json:"preview"`
}

// decodePreview reads a save's preview; ok false means it is not a PNG
// within MaxPreviewBytes.
func decodePreview(p *string) (png *[]byte, ok bool) {
	if p == nil {
		return nil, true
	}
	b, err := base64.StdEncoding.DecodeString(*p)
	if err != nil || len(b) > MaxPreviewBytes || (len(b) > 0 && !bytes.HasPrefix(b, pngSignature)) {
		return nil, false
	}
	return &b, true
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := helper.ParseUUID(w, r, "id")
	if !ok {
		return
	}
	var req saveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	preview, ok := decodePreview(req.Preview)
	if !ok {
		helper.RespondErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("preview must be a base64 PNG of at most %d KiB", MaxPreviewBytes>>10))
		return
	}
	b, err := h.Store.SaveBoard(r.Context(), userID, id, req.Snapshot, req.SnapshotVersion, req.Doc, req.Revision, req.EditedAt, preview)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
		case errors.Is(err, ErrRevisionConflict):
			helper.RespondErrorJSON(w, http.StatusConflict, "stale revision: refresh and retry")
		default:
			helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to save board")
		}
		return
	}
	helper.RespondJSON(w, http.StatusOK, b)
}

type renameRequest struct {
	Title    string     `json:"title"`
	EditedAt *time.Time `json:"edited_at"`
}

func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := helper.ParseUUID(w, r, "id")
	if !ok {
		return
	}
	var req renameRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "title is required")
		return
	}
	b, err := h.Store.RenameBoard(r.Context(), userID, id, req.Title, req.EditedAt)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
			return
		}
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to rename board")
		return
	}
	helper.RespondJSON(w, http.StatusOK, b)
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	userID, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := helper.ParseUUID(w, r, "id")
	if !ok {
		return
	}
	if err := h.Store.DeleteBoard(r.Context(), userID, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
			return
		}
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to delete board")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
