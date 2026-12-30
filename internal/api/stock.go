package api

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"

	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/partbook"
	"github.com/team6083/work-orders/internal/store"
)

// stockPart is what a work order needs to know about a part of the catalog.
type stockPart struct {
	ID     string
	Name   string
	Active bool
}

func errStockUnavailable(items []map[string]any) *httpx.APIError {
	return httpx.Conflict("stock_unavailable", "An inactive stock part cannot be chosen.").WithDetails("items", items)
}

// stockParts looks up the parts with the given ids, all at once. An id the
// catalog does not know is missing from the result.
func (a *App) stockParts(ctx context.Context, ids map[string]bool) (map[string]stockPart, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	found, err := a.Partbook.Parts(ctx, slices.Collect(maps.Keys(ids)))
	if err != nil {
		return nil, a.partbookError(ctx, err)
	}
	out := map[string]stockPart{}
	for id, p := range found {
		out[id] = stockPart{ID: p.ID, Name: p.Name, Active: p.Status == partbook.StatusActive}
	}
	return out, nil
}

// partbookError is the answer to a failure of the parts catalog. What partbook
// said is only logged.
func (a *App) partbookError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, partbook.ErrNotConfigured):
		return errStockCatalog()
	case errors.Is(err, partbook.ErrRejected):
		// A bad request of this service: an internal error, not partbook's.
		return err
	}
	a.Logger.LogAttrs(ctx, slog.LevelWarn, "reading partbook failed",
		slog.String("error", err.Error()), slog.String("request_id", httpx.RequestID(ctx)))
	if errors.Is(err, partbook.ErrTimeout) {
		return httpx.UpstreamTimeout("The parts catalog did not answer in time; describe the stock in stockSpec instead.")
	}
	return httpx.UpstreamUnavailable("The parts catalog is unavailable; describe the stock in stockSpec instead.")
}

// chooseStock looks up the stock part of a patch when it is new to one of wos,
// so that apply can set it. It comes after every other check, as only it needs
// the catalog. prefix is where the patch is in the request.
func (a *App) chooseStock(ctx context.Context, prefix string, wos []store.WorkOrder, p *workOrderPatch) error {
	var items []map[string]any
	for i := range wos {
		if p.newStockPart(&wos[i]) {
			items = append(items, map[string]any{"id": wos[i].ID})
		}
	}
	if len(items) == 0 {
		return nil
	}
	id := *p.StockPartID.Value
	parts, err := a.stockParts(ctx, map[string]bool{id: true})
	if err != nil {
		return err
	}
	part, ok := parts[id]
	switch {
	case !ok:
		return httpx.InvalidRequest("Invalid request.", *notFoundError(prefix+"stockPartId", "No such stock part."))
	case !part.Active:
		return errStockUnavailable(items)
	}
	p.stock = &part
	return nil
}
