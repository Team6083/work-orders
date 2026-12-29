// Package store owns the MongoDB connection, the document types, the indexes
// and the transaction runner.
//
// IDs: a document's _id is an opaque string, the hex form of a freshly
// generated MongoDB ObjectID (see NewID), except users, whose _id is the
// token's "sub". ObjectIDs are unique across processes without coordination
// and sort roughly by creation time. The API exposes the same string as "id";
// clients must treat it as opaque.
package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// Collection names.
const (
	CollUsers     = "users"
	CollWorkshops = "workshops"
	CollProcesses = "processes"
	CollBindings  = "bindings"

	CollOrders          = "orders"
	CollWorkOrders      = "workOrders"
	CollWorkOrderEvents = "workOrderEvents"
	CollRecords         = "workOrderRecords"
	CollIntakeRequests  = "intakeRequests"
	CollCounters        = "counters"

	CollOutsourceJobs      = "outsourceJobs"
	CollOutsourceJobEvents = "outsourceJobEvents"
)

// Store is a handle on one MongoDB database.
type Store struct {
	client *mongo.Client
	db     *mongo.Database
}

// Connect creates a client for uri and selects database dbName. It does not
// contact the server; use Ping to verify the connection.
func Connect(ctx context.Context, uri, dbName string) (*Store, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}
	return &Store{client: client, db: client.Database(dbName)}, nil
}

// Client returns the underlying client.
func (s *Store) Client() *mongo.Client { return s.client }

// DB returns the selected database.
func (s *Store) DB() *mongo.Database { return s.db }

// Name returns the database name.
func (s *Store) Name() string { return s.db.Name() }

// Users returns the users collection.
func (s *Store) Users() *mongo.Collection { return s.db.Collection(CollUsers) }

// Workshops returns the workshops collection.
func (s *Store) Workshops() *mongo.Collection { return s.db.Collection(CollWorkshops) }

// Processes returns the collection of machining process options.
func (s *Store) Processes() *mongo.Collection { return s.db.Collection(CollProcesses) }

// Bindings returns the collection of role bindings.
func (s *Store) Bindings() *mongo.Collection { return s.db.Collection(CollBindings) }

// Orders returns the orders collection.
func (s *Store) Orders() *mongo.Collection { return s.db.Collection(CollOrders) }

// WorkOrders returns the work orders collection.
func (s *Store) WorkOrders() *mongo.Collection { return s.db.Collection(CollWorkOrders) }

// WorkOrderEvents returns the collection of work order history.
func (s *Store) WorkOrderEvents() *mongo.Collection { return s.db.Collection(CollWorkOrderEvents) }

// Records returns the collection of production and inspection records.
func (s *Store) Records() *mongo.Collection { return s.db.Collection(CollRecords) }

// IntakeRequests returns the collection of received submissions.
func (s *Store) IntakeRequests() *mongo.Collection { return s.db.Collection(CollIntakeRequests) }

// Counters returns the collection of running numbers.
func (s *Store) Counters() *mongo.Collection { return s.db.Collection(CollCounters) }

// OutsourceJobs returns the outsource jobs collection.
func (s *Store) OutsourceJobs() *mongo.Collection { return s.db.Collection(CollOutsourceJobs) }

// OutsourceJobEvents returns the collection of outsource job history.
func (s *Store) OutsourceJobEvents() *mongo.Collection {
	return s.db.Collection(CollOutsourceJobEvents)
}

// Ping checks that the primary is reachable.
func (s *Store) Ping(ctx context.Context) error {
	return s.client.Ping(ctx, readpref.Primary())
}

// Close disconnects the client.
func (s *Store) Close(ctx context.Context) error { return s.client.Disconnect(ctx) }

// NewID returns a new opaque document id.
func NewID() string { return bson.NewObjectID().Hex() }
