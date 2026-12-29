package api

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/store"
)

type orderSourceView struct {
	System       string  `json:"system"`
	ProjectKey   *string `json:"projectKey"`
	BomReleaseNo *string `json:"bomReleaseNo"`
}

type progressView struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
	Cancelled int `json:"cancelled"`
}

type orderView struct {
	ID        string          `json:"id"`
	Workshop  string          `json:"workshop"`
	No        int64           `json:"no"`
	Title     string          `json:"title"`
	Source    orderSourceView `json:"source"`
	Requester actorView       `json:"requester"`
	Version   int64           `json:"version"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	Progress  progressView    `json:"progress"`
	// WorkOrders is left out of lists.
	WorkOrders []workOrderView `json:"workOrders,omitempty"`
}

func newOrderView(o *store.Order, workshopKey string, us knownUsers, p progressView) orderView {
	return orderView{
		ID: o.ID, Workshop: workshopKey, No: o.No, Title: o.Title,
		Source:    orderSourceView(o.Source),
		Requester: us.actor(o.RequesterID), Version: o.Version,
		CreatedAt: o.CreatedAt.UTC(), UpdatedAt: o.UpdatedAt.UTC(), Progress: p,
	}
}

type sourceView struct {
	System       string  `json:"system"`
	ProjectKey   *string `json:"projectKey"`
	ItemID       *string `json:"itemId"`
	BomReleaseNo *string `json:"bomReleaseNo"`
}

type partView struct {
	PartNumber   string `json:"partNumber"`
	Name         string `json:"name"`
	Revision     string `json:"revision"`
	Material     string `json:"material"`
	FileLocation string `json:"fileLocation"`
}

type countsView struct {
	Produced           int `json:"produced"`
	Passed             int `json:"passed"`
	Rework             int `json:"rework"`
	Scrapped           int `json:"scrapped"`
	AwaitingInspection int `json:"awaitingInspection"`
	Remaining          int `json:"remaining"`
}

type orderRef struct {
	ID    string `json:"id"`
	No    int64  `json:"no"`
	Title string `json:"title"`
}

type processRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type outsourceJobRef struct {
	ID         string  `json:"id"`
	No         int64   `json:"no"`
	Stage      string  `json:"stage"`
	VendorName string  `json:"vendorName"`
	ExpectedAt *string `json:"expectedAt"`
}

type workOrderView struct {
	ID          string      `json:"id"`
	Workshop    string      `json:"workshop"`
	Order       orderRef    `json:"order"`
	No          int64       `json:"no"`
	Status      string      `json:"status"`
	Source      sourceView  `json:"source"`
	Part        partView    `json:"part"`
	Quantity    int         `json:"quantity"`
	DueDate     *string     `json:"dueDate"`
	Note        string      `json:"note"`
	Requester   actorView   `json:"requester"`
	Counts      countsView  `json:"counts"`
	Process     *processRef `json:"process"`
	StockPartID *string     `json:"stockPartId"`
	StockSpec   string      `json:"stockSpec"`
	StockKey    string      `json:"stockKey"`
	StockSource string      `json:"stockSource"`
	Machine     string      `json:"machine"`
	Fulfillment string      `json:"fulfillment"`
	// OutsourceJob is null for work that is in no outsource job.
	OutsourceJob *outsourceJobRef `json:"outsourceJob"`
	Assignee     *actorView       `json:"assignee"`
	Priority     string           `json:"priority"`
	StatusReason *string          `json:"statusReason"`
	ClosedShort  bool             `json:"closedShort"`
	Overdue      bool             `json:"overdue"`
	Version      int64            `json:"version"`
	CreatedAt    time.Time        `json:"createdAt"`
	UpdatedAt    time.Time        `json:"updatedAt"`
}

func isFinished(status string) bool {
	return status == store.StatusCompleted || status == store.StatusCancelled
}

// findByIDs reads the documents with the given ids in one query, with no query
// at all when there are none.
func findByIDs[T any](ctx context.Context, coll *mongo.Collection, ids map[string]bool, opts ...options.Lister[options.FindOptions]) ([]T, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	in := bson.A{}
	for id := range ids {
		in = append(in, id)
	}
	cur, err := coll.Find(ctx, bson.M{"_id": bson.M{"$in": in}}, opts...)
	if err != nil {
		return nil, err
	}
	var out []T
	err = cur.All(ctx, &out)
	return out, err
}

func (a *App) workshopKeys(ctx context.Context, ids map[string]bool) (map[string]string, error) {
	ws, err := findByIDs[store.Workshop](ctx, a.Store.Workshops(), ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, w := range ws {
		out[w.ID] = w.Key
	}
	return out, nil
}

// workOrderViews builds the responses for wos with one read each of users,
// processes, orders, outsource jobs and workshops. have are orders already
// loaded, which are not read again; the users moreUsers are read along.
func (a *App) workOrderViews(ctx context.Context, wos []store.WorkOrder, have []store.Order, moreUsers ...string) ([]workOrderView, knownUsers, error) {
	orders := map[string]store.Order{}
	for _, o := range have {
		orders[o.ID] = o
	}
	userIDs := moreUsers
	orderIDs, processIDs, workshopIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	jobIDs := map[string]bool{}
	for _, w := range wos {
		if w.OutsourceJobID != nil {
			jobIDs[*w.OutsourceJobID] = true
		}
		userIDs = append(userIDs, w.RequesterID)
		if w.AssigneeID != nil {
			userIDs = append(userIDs, *w.AssigneeID)
		}
		if _, ok := orders[w.OrderID]; !ok {
			orderIDs[w.OrderID] = true
		}
		if w.ProcessID != nil {
			processIDs[*w.ProcessID] = true
		}
		workshopIDs[w.WorkshopID] = true
	}
	found, err := findByIDs[store.Order](ctx, a.Store.Orders(), orderIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, o := range found {
		orders[o.ID] = o
	}
	ps, err := findByIDs[store.Process](ctx, a.Store.Processes(), processIDs)
	if err != nil {
		return nil, nil, err
	}
	names := map[string]string{}
	for _, p := range ps {
		names[p.ID] = p.Name
	}
	foundJobs, err := findByIDs[store.OutsourceJob](ctx, a.Store.OutsourceJobs(), jobIDs)
	if err != nil {
		return nil, nil, err
	}
	jobs := map[string]*outsourceJobRef{}
	for _, j := range foundJobs {
		jobs[j.ID] = &outsourceJobRef{ID: j.ID, No: j.No, Stage: j.Stage, VendorName: j.Vendor.Name, ExpectedAt: j.ExpectedAt}
	}
	keys, err := a.workshopKeys(ctx, workshopIDs)
	if err != nil {
		return nil, nil, err
	}
	us := a.usersByID(ctx, userIDs...)
	today := a.today()
	out := make([]workOrderView, len(wos))
	for i, w := range wos {
		o := orders[w.OrderID]
		v := workOrderView{
			ID: w.ID, Workshop: keys[w.WorkshopID], Order: orderRef{w.OrderID, o.No, o.Title}, No: w.No, Status: w.Status,
			Source:   sourceView(w.Source),
			Part:     partView(w.Part),
			Quantity: w.Quantity, DueDate: w.DueDate, Note: w.Note, Requester: us.actor(w.RequesterID),
			Counts: countsView(w.Counts), StockPartID: w.StockPartID, StockSpec: w.StockSpec, StockKey: w.StockKey,
			StockSource: w.StockSource, Machine: w.Machine, Fulfillment: w.Fulfillment, Priority: w.Priority,
			StatusReason: w.StatusReason, ClosedShort: w.ClosedShort,
			Overdue: !isFinished(w.Status) && w.DueDate != nil && *w.DueDate < today,
			Version: w.Version, CreatedAt: w.CreatedAt.UTC(), UpdatedAt: w.UpdatedAt.UTC(),
		}
		if w.ProcessID != nil {
			v.Process = &processRef{ID: *w.ProcessID, Name: names[*w.ProcessID]}
		}
		if w.OutsourceJobID != nil {
			v.OutsourceJob = jobs[*w.OutsourceJobID]
		}
		if w.AssigneeID != nil {
			actor := us.actor(*w.AssigneeID)
			v.Assignee = &actor
		}
		out[i] = v
	}
	return out, us, nil
}

// fullOrderView is one order with all of its work orders, by number.
func (a *App) fullOrderView(ctx context.Context, o *store.Order) (orderView, error) {
	cur, err := a.Store.WorkOrders().Find(ctx, bson.M{"orderId": o.ID}, options.Find().SetSort(bson.D{{Key: "no", Value: 1}}))
	if err != nil {
		return orderView{}, err
	}
	var wos []store.WorkOrder
	if err := cur.All(ctx, &wos); err != nil {
		return orderView{}, err
	}
	views, us, err := a.workOrderViews(ctx, wos, []store.Order{*o}, o.RequesterID)
	if err != nil {
		return orderView{}, err
	}
	p := progressView{Total: len(wos)}
	for _, w := range wos {
		switch w.Status {
		case store.StatusCompleted:
			p.Completed++
		case store.StatusCancelled:
			p.Cancelled++
		}
	}
	keys, err := a.workshopKeys(ctx, map[string]bool{o.WorkshopID: true})
	if err != nil {
		return orderView{}, err
	}
	v := newOrderView(o, keys[o.WorkshopID], us, p)
	v.WorkOrders = views
	return v, nil
}
