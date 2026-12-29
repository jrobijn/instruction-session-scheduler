package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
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

// isUniqueErr reports whether err violates the unique key named key: the CONSTRAINT name in
// the schema, or PRIMARY for the primary key of the table written to. Other errors, including
// violations of other keys, stay internal errors.
func isUniqueErr(err error, key string) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != erDupEntry {
		return false
	}

	// The message reads "Duplicate entry '<value>' for key '<key>'"; the value can contain
	// anything, so match from the end.
	return strings.HasSuffix(me.Message, " for key '"+key+"'")
}

// erDupEntry is MariaDB's ER_DUP_ENTRY.
const erDupEntry = 1062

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
