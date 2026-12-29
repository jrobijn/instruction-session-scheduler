package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db/dbtest"
)

// These tables pin the edge cases of small helpers.

func TestIsUniqueErr(t *testing.T) {
	d := dbtest.Empty(t)
	for _, q := range []string{
		"CREATE TABLE t (a VARCHAR(20), ab VARCHAR(20), b INT, c INT, CONSTRAINT t_a UNIQUE (a), CONSTRAINT t_ab UNIQUE (ab), CONSTRAINT t_b_c UNIQUE (b, c))",
		"CREATE TABLE p (x INT, y INT, PRIMARY KEY (x, y))",
		"INSERT INTO t VALUES ('a', 'ab', 1, 1), ('x'' for key ''t_ab', 'q', 3, 3)",
		"INSERT INTO p VALUES (1, 1)",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	insert := func(q string) error { _, err := d.Exec(q); return err }
	dupA := insert("INSERT INTO t VALUES ('a', 'x', 2, 2)")
	dupAB := insert("INSERT INTO t VALUES ('x', 'ab', 2, 2)")
	dupBC := insert("INSERT INTO t VALUES ('x', 'y', 1, 1)")
	dupPK := insert("INSERT INTO p VALUES (1, 1)")
	// A duplicate of t_a whose value reads like the end of a message about t_ab.
	dupLookalike := insert("INSERT INTO t VALUES ('x'' for key ''t_ab', 'r', 4, 4)")

	for _, tc := range []struct {
		name string
		err  error
		key  string
		want bool
	}{
		{"single column", dupA, "t_a", true},
		{"other key", dupA, "t_ab", false},
		{"key name prefix", dupAB, "t_a", false},
		{"composite", dupBC, "t_b_c", true},
		{"primary key", dupPK, "PRIMARY", true},
		{"value that names another key", dupLookalike, "t_a", true},
		{"key named in the value", dupLookalike, "t_ab", false},
		{"nil", nil, "t_a", false},
		{"untyped error", errors.New("Duplicate entry 'a' for key 't_a'"), "t_a", false},
	} {
		if got := isUniqueErr(tc.err, tc.key); got != tc.want {
			t.Errorf("%s: isUniqueErr(%v, %q) = %v", tc.name, tc.err, tc.key, got)
		}
	}
}

func TestEncodeJSON(t *testing.T) {
	if got := encodeJSON(map[string]any{"html": "<b>&</b>"}); got != `{"html":"<b>&</b>"}` {
		t.Errorf("encodeJSON = %s", got)
	}
}

// An {id} that isn't an integer can't name a row, so it gets the resource's usual 404.
func TestPathIDNotAnInteger(t *testing.T) {
	e := newTestEnv(t)
	group := e.group("A")
	timetable, _ := e.timetable("09:00")
	session := e.session("2030-01-01", timetable)
	draft := e.insert("INSERT INTO timetables (name, status) VALUES ('Draft', 'draft') RETURNING id")
	for _, tc := range []struct{ method, path, msg string }{
		{http.MethodGet, "/api/disciplines/abc", "Discipline not found"},
		{http.MethodPut, "/api/groups/1.0", "Group not found"},
		{http.MethodGet, "/api/instructors/x", "Instructor not found"},
		{http.MethodGet, "/api/students/abc", "Student not found"},
		{http.MethodGet, "/api/students/abc/groups", "Student not found"},
		{http.MethodGet, "/api/timetables/abc", "Timetable not found"},
		{http.MethodGet, "/api/sessions/abc", "Training session not found"},
		{http.MethodDelete, "/api/buddy-groups/abc", "Buddy group not found"},
		{http.MethodGet, "/api/sessions/abc/events", "Not found"},
		// Second path ids, behind an existing first one.
		{http.MethodDelete, fmt.Sprintf("/api/groups/%d/members/abc", group), "Member not found"},
		{http.MethodPost, fmt.Sprintf("/api/groups/%d/disciplines/abc", group), "Discipline not found"},
		{http.MethodDelete, fmt.Sprintf("/api/sessions/%d/instructors/abc", session), "Assignment not found"},
		{http.MethodPost, fmt.Sprintf("/api/sessions/%d/invitations/abc/withdraw", session), "Invitation not found"},
		{http.MethodDelete, fmt.Sprintf("/api/timetables/%d/timeslots/abc", draft), "Timeslot not found"},
	} {
		e.admin(tc.method, tc.path, map[string]any{}).wantError(http.StatusNotFound, tc.msg)
	}
}

func TestDecode(t *testing.T) {
	type body struct {
		A int `json:"a"`
	}

	post := func(s string) *http.Request { return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(s)) }

	if v, err := decode[body](post(`{"a":1}`)); err != nil || v.A != 1 {
		t.Fatalf("decode = %v, %v", v, err)
	}

	for name, tc := range map[string]struct{ body, want string }{
		"empty":      {"", "Invalid JSON body"},
		"malformed":  {"{", "Invalid JSON body"},
		"wrong type": {`{"a":"x"}`, "Invalid JSON body"},
		"too large":  {`{"b":"` + strings.Repeat("x", 1<<20) + `"}`, "Invalid JSON body"},
	} {
		if _, err := decode[body](post(tc.body)); err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
