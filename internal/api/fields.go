package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/team6083/work-orders/internal/httpx"
)

// Limits of order and work order fields, in characters unless said otherwise.
const (
	maxItems        = 100
	maxQuantity     = 9999
	maxTitle        = 100
	maxPartNumber   = 60
	maxPartName     = 100
	maxRevision     = 20
	maxMaterial     = 100
	maxFileLocation = 500
	maxNote         = 2000
	maxReason       = 2000
	maxStockSpec    = 200
	maxStockSource  = 100
	maxMachine      = 100
	maxID           = 100
	maxBomReleaseNo = 50
	maxPersonName   = 200
)

// optional is a request field whose absence and null differ: Set tells that the
// field was sent, and Value is nil when it was sent as null.
type optional[T any] struct {
	Set   bool
	Value *T
}

// UnmarshalJSON is called only for fields that are present. Objects are decoded
// as strictly as the rest of the body.
func (o *optional[T]) UnmarshalJSON(b []byte) error {
	o.Set, o.Value = true, nil
	if string(b) == "null" {
		return nil
	}
	o.Value = new(T)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(o.Value)
}

// decodeOptionalJSON is httpx.DecodeJSON for an endpoint whose body may be
// left out entirely.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) *httpx.APIError {
	if r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	return httpx.DecodeJSON(w, r, dst)
}

func fieldErr(field, code, message string) *httpx.FieldError {
	return &httpx.FieldError{Field: field, Code: code, Message: message}
}

func nullError(field string) *httpx.FieldError {
	return fieldErr(field, httpx.FieldInvalid, "Must not be null.")
}

func notFoundError(field, message string) *httpx.FieldError {
	return fieldErr(field, httpx.FieldNotFound, message)
}

// maxLength checks a free text that may be empty.
func maxLength(field, value string, max int) *httpx.FieldError {
	if utf8.RuneCountInString(value) > max {
		return fieldErr(field, httpx.FieldTooLong, fmt.Sprintf("Must be at most %d characters.", max))
	}
	return nil
}

// requiredText checks a text that must be present and not empty.
func requiredText(field, value string, max int) *httpx.FieldError {
	if value == "" {
		return fieldErr(field, httpx.FieldRequired, "Field is required.")
	}
	return maxLength(field, value, max)
}

func quantityError(field string, q *int) *httpx.FieldError {
	switch {
	case q == nil:
		return fieldErr(field, httpx.FieldRequired, "Field is required.")
	case *q < 1 || *q > maxQuantity:
		return fieldErr(field, httpx.FieldOutOfRange, fmt.Sprintf("Must be between 1 and %d.", maxQuantity))
	}
	return nil
}

// isDate reports whether s is a real date written YYYY-MM-DD.
func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

func dateError(field string, date *string) *httpx.FieldError {
	if date != nil && !isDate(*date) {
		return fieldErr(field, httpx.FieldInvalid, "Must be a date written YYYY-MM-DD.")
	}
	return nil
}

func enumError(field, value string, allowed ...string) *httpx.FieldError {
	if !slices.Contains(allowed, value) {
		return fieldErr(field, httpx.FieldInvalid, "Must be one of "+strings.Join(allowed, ", ")+".")
	}
	return nil
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// value is what p points to, or nil, for a history entry.
func value(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
