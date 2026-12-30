package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/partbook"
)

// maxStockQuery is the longest search partbook takes, in characters.
const maxStockQuery = 200

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/stock-parts", a.handle(a.listStockParts))
	})
}

type stockPartView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// stockCursor wraps the cursor of partbook.
type stockCursor struct {
	Next string `json:"next"`
}

// listStockParts searches the active parts of the catalog. They are read with
// this service's account, so whoever may view work orders sees them.
func (a *App) listStockParts(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.authenticateFor(r, authz.WorkOrdersView); err != nil {
		return err
	}
	ctx := r.Context()
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	query := r.URL.Query().Get("query")
	switch {
	case !utf8.ValidString(query) || strings.ContainsRune(query, 0):
		return httpx.InvalidField("query", httpx.FieldInvalid, "Must be valid text.")
	case utf8.RuneCountInString(query) > maxStockQuery:
		return httpx.InvalidField("query", httpx.FieldTooLong, "Must be at most 200 characters.")
	case strings.TrimSpace(query) == "":
		query = ""
	}
	badCursor := httpx.InvalidField("cursor", httpx.FieldInvalid, "cursor is not valid.")
	var c stockCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok && c.Next == "" {
		return badCursor
	}
	parts, next, err := a.Partbook.Search(ctx, query, a.Config.PartbookStockCategoryID, c.Next, page.Limit)
	switch {
	// The only part of the request that partbook gets unchecked.
	case errors.Is(err, partbook.ErrRejected) && c.Next != "":
		return badCursor
	case err != nil:
		return a.partbookError(ctx, err)
	}
	out := make([]stockPartView, len(parts))
	for i, p := range parts {
		out[i] = stockPartView{ID: p.ID, Name: p.Name, Description: p.Description}
	}
	if next != "" {
		next = httpx.EncodeCursor(stockCursor{Next: next})
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}
