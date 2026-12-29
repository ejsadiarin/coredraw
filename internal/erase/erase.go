// Package erase deletes everything a deleted user owned here (coregateway#279).
package erase

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coredraw/internal/auth"
	"github.com/ejsadiarin/coredraw/internal/helper"
)

// Scope is what a token needs to erase its own user's data. Only the gateway
// mints it, for a user whose deletion is due; no session or API key can hold
// it.
const Scope = "gateway:erase"

// tables hold rows by user_id.
var tables = []string{"boards"}

// Handler serves DELETE /api/coredraw/owner.
type Handler struct {
	Pool *pgxpool.Pool
}

// ServeHTTP erases the token's own user, and nobody else: it takes no id, and
// refuses a token that acts for another. Safe to repeat.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	owner, ok := auth.UserIDFromContext(r.Context())
	if !ok || owner == uuid.Nil || !auth.HasScope(r.Context(), Scope) {
		helper.RespondErrorJSON(w, http.StatusForbidden, "only the gateway erases a user")
		return
	}
	if _, acting := auth.ActAsFromContext(r.Context()); acting {
		helper.RespondErrorJSON(w, http.StatusForbidden, "erasing never acts for another user")
		return
	}
	n, err := Owner(r.Context(), h.Pool, owner)
	if err != nil {
		slog.Error("erase: failed", "error", err, "owner", owner)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't erase this user's data")
		return
	}
	slog.Info("erase: done", "owner", owner, "rows", n)
	w.WriteHeader(http.StatusNoContent)
}

// Owner deletes every row of owner's, all or nothing, and returns how many.
// Rows without an owner column of their own go with the row they belong to.
func Owner(ctx context.Context, pool *pgxpool.Pool, owner uuid.UUID) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var rows int64
	for _, table := range tables {
		tag, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE user_id = $1", owner)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", table, err)
		}
		rows += tag.RowsAffected()
	}
	return rows, tx.Commit(ctx)
}
