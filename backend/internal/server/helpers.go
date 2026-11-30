package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// decode reads a JSON request body of at most 1 MiB into a T. Any failure returns an error
// meant for the client as a 400.
//
// In request structs, optional fields of a partial update are pointers: nil binds as NULL, so
// `col = COALESCE(?, col)` keeps the stored value.
func decode[T any](r *http.Request) (T, error) {
	var v T
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&v); err != nil {
		return v, errors.New("Invalid JSON body")
	}

	return v, nil
}

// isUniqueErr reports whether err violates exactly the UNIQUE or PRIMARY KEY constraint over
// columns, as "table.column" in declaration order. Other violations stay internal errors.
func isUniqueErr(err error, columns ...string) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}

	if code := se.Code(); code != sqlite3.SQLITE_CONSTRAINT_UNIQUE && code != sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
		return false
	}

	// The message reads "... UNIQUE constraint failed: t.a, t.b (2067)".
	_, failed, ok := strings.Cut(se.Error(), "UNIQUE constraint failed: ")
	if !ok {
		return false
	}

	failed = strings.TrimSuffix(failed, fmt.Sprintf(" (%d)", se.Code()))
	return failed == strings.Join(columns, ", ")
}

// pathID parses an integer path parameter. Callers answer a non-integer with the same 404 as
// an unknown id.
func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil
}

// encodeJSON encodes v for storage (decision logs) without escaping <, > and &.
func encodeJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}
