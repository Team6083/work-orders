package store

import "time"

// NameProfile holds a user's name claims under their token claim names.
type NameProfile map[string]string

// User is a snapshot of a person, keyed by the token's "sub". It is the only
// place names are stored; other documents refer to people by sub.
type User struct {
	ID      string      `bson:"_id"`
	Email   string      `bson:"email"`
	Name    string      `bson:"name"`
	Profile NameProfile `bson:"profile"` // null when there are no name claims
	// TokenIat is the "iat" of the token the snapshot came from, nil when it
	// did not come from a dated token, and 1970 when another system told about
	// the person.
	TokenIat *time.Time `bson:"tokenIat"`
	// SearchNames are lower-case values a user search matches the start of.
	SearchNames []string `bson:"searchNames"`
}

// Workshop is a place that makes things; access is granted per workshop.
type Workshop struct {
	ID        string    `bson:"_id"`
	Key       string    `bson:"key"`
	Name      string    `bson:"name"`
	IsDefault bool      `bson:"isDefault"`
	CreatedAt time.Time `bson:"createdAt"`
}

// Process statuses.
const (
	ProcessActive  = "active"
	ProcessRetired = "retired"
)

// Process is a machining process a workshop offers. Version starts at 1 and
// increases by one on every write.
type Process struct {
	ID         string    `bson:"_id"`
	WorkshopID string    `bson:"workshopId"`
	Name       string    `bson:"name"`
	NameLower  string    `bson:"nameLower"`
	Status     string    `bson:"status"`
	SortOrder  int32     `bson:"sortOrder"`
	Version    int64     `bson:"version"`
	CreatedAt  time.Time `bson:"createdAt"`
	UpdatedAt  time.Time `bson:"updatedAt"`
}

// Binding scope and subject types.
const (
	ScopeWorkshop = "workshop"

	SubjectGroup      = "group"
	SubjectRealmRole  = "realm_role"
	SubjectClientRole = "client_role"
	SubjectUser       = "user"
)

// Binding gives a subject roles on a scope.
type Binding struct {
	ID          string `bson:"_id"`
	ScopeType   string `bson:"scopeType"`
	ScopeID     string `bson:"scopeId"`
	SubjectType string `bson:"subjectType"`
	Subject     string `bson:"subject"`
	// Roles are role keys, in the order of the role table.
	Roles       []string  `bson:"roles"`
	CreatedByID string    `bson:"createdById"`
	CreatedAt   time.Time `bson:"createdAt"`
	Version     int64     `bson:"version"`
}
