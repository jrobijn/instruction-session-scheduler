package server

// Test harness for the server package: every test gets its own migrated SQLite database and
// a Server behind its real HTTP handler. Fixtures are inserted with SQL so tests state exactly
// the rows they depend on; requests go through the full stack (auth, routing, handlers).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/auth"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/config"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/email"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/sse"
)

const (
	testAdminPassword = "test-password"
	testJWTSecret     = "test-jwt-secret"
)

type testEnv struct {
	t       *testing.T
	srv     *Server
	db      *db.DB
	handler http.Handler
	cookie  *http.Cookie

	// counters for unique fixture values
	students, instructors, groups, disciplines int

	mailMu   sync.Mutex
	mail     []sentEmail
	failMail map[string]bool // addresses whose emails fail to send; see failMailTo
}

type sentEmail struct {
	To, Subject, Text, HTML string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { d.Close() })
	if err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		AdminPassword: testAdminPassword,
		JWTSecret:     testJWTSecret,
		FrontendURL:   "http://frontend.test",
		PublicDir:     t.TempDir(),
	}
	e := &testEnv{t: t, db: d}
	mailer := email.NewCapturing(email.Config{FrontendURL: cfg.FrontendURL}, func(to, subject, text, html string) error {
		e.mailMu.Lock()
		defer e.mailMu.Unlock()

		if e.failMail[to] {
			return errors.New("test: send failed")
		}

		e.mail = append(e.mail, sentEmail{to, subject, text, html})
		return nil
	})

	e.srv = New(cfg, d, sse.NewHub(), mailer)
	e.handler = e.srv.Handler()
	t.Cleanup(e.srv.Stop)

	token, err := auth.Sign(testJWTSecret, "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	e.cookie = &http.Cookie{Name: authCookie, Value: token}
	return e
}

// sentMail returns the emails sent so far.
func (e *testEnv) sentMail() []sentEmail {
	e.mailMu.Lock()
	defer e.mailMu.Unlock()

	return append([]sentEmail(nil), e.mail...)
}

// failMailTo makes emails to addr fail to send (fail false: succeed again). Failed emails are
// not recorded.
func (e *testEnv) failMailTo(addr string, fail bool) {
	e.mailMu.Lock()
	defer e.mailMu.Unlock()

	if e.failMail == nil {
		e.failMail = map[string]bool{}
	}

	e.failMail[addr] = fail
}

// mailTo returns the emails sent to an address.
func (e *testEnv) mailTo(addr string) []sentEmail {
	var out []sentEmail
	for _, m := range e.sentMail() {
		if m.To == addr {
			out = append(out, m)
		}
	}

	return out
}

// pinClock makes the server's clock return now. Timers still run on the real clock.
func (e *testEnv) pinClock(now time.Time) {
	e.srv.mu.Lock() // timer callbacks read the clock under mu
	defer e.srv.mu.Unlock()

	e.srv.now = func() time.Time { return now }
}

// --- requests ---------------------------------------------------------------------------

type response struct {
	t    *testing.T
	Code int
	Body []byte
	rec  *httptest.ResponseRecorder
}

func (e *testEnv) request(method, path string, body any, withAuth bool) *response {
	e.t.Helper()
	var reader *bytes.Reader
	switch b := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case string:
		reader = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}

		reader = bytes.NewReader(raw)
	}

	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if withAuth {
		req.AddCookie(e.cookie)
	}

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	// Emails are sent, and their outcome recorded, in the background: wait so tests see the
	// state the request leads to.
	e.srv.mailer.Wait()
	return &response{t: e.t, Code: rec.Code, Body: rec.Body.Bytes(), rec: rec}
}

// admin sends an authenticated request; public sends one without the auth cookie.
func (e *testEnv) admin(method, path string, body any) *response {
	e.t.Helper()
	return e.request(method, path, body, true)
}

func (e *testEnv) public(method, path string, body any) *response {
	e.t.Helper()
	return e.request(method, path, body, false)
}

func (r *response) status(want int) *response {
	r.t.Helper()
	if r.Code != want {
		r.t.Fatalf("status = %d, want %d; body: %s", r.Code, want, r.Body)
	}

	return r
}

func (r *response) object() map[string]any {
	r.t.Helper()
	var v map[string]any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		r.t.Fatalf("decode object: %v; body: %s", err, r.Body)
	}

	return v
}

func (r *response) array() []map[string]any {
	r.t.Helper()
	var v []map[string]any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		r.t.Fatalf("decode array: %v; body: %s", err, r.Body)
	}

	return v
}

// wantError asserts an error response with the given status and message.
func (r *response) wantError(status int, msg string) {
	r.t.Helper()
	r.status(status)
	if got := r.object()["error"]; got != msg {
		r.t.Fatalf("error = %q, want %q", got, msg)
	}
}

// rejected is an admin request that must fail with an error response before changing
// anything, so many can run against one testEnv.
type rejected struct {
	method, path string
	body         any
	status       int
	msg          string
}

// notFound is a request whose path names no row (or isn't an integer); body, if given, is
// valid so the 404 isn't preempted by body validation.
func notFound(method, path string, body any, msg string) rejected {
	return rejected{method, path, body, http.StatusNotFound, msg}
}

// badJSON is a request with a malformed JSON body.
func badJSON(method, path string) rejected {
	return rejected{method, path, "{", http.StatusBadRequest, "Invalid JSON body"}
}

// wantRejected sends each request and checks its error response.
func (e *testEnv) wantRejected(cases ...rejected) {
	e.t.Helper()
	for _, c := range cases {
		r := e.admin(c.method, c.path, c.body)
		var got struct {
			Error string `json:"error"`
		}
		json.Unmarshal(r.Body, &got)
		if r.Code != c.status || got.Error != c.msg {
			e.t.Errorf("%s %s: %d %q, want %d %q", c.method, c.path, r.Code, got.Error, c.status, c.msg)
		}
	}
}

// --- database ---------------------------------------------------------------------------

// exec runs a statement.
func (e *testEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(query, args...); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}

// insert runs an INSERT ... RETURNING id and returns the id.
func (e *testEnv) insert(query string, args ...any) int64 {
	e.t.Helper()
	var id int64
	if err := e.db.QueryRow(query, args...).Scan(&id); err != nil {
		e.t.Fatalf("insert %q: %v", query, err)
	}

	return id
}

// rows runs an ad-hoc query for assertions and returns each row as a column -> value map
// (TEXT as string, INTEGER as int64, NULL as nil; BLOBs become strings).
func (e *testEnv) rows(query string, args ...any) []map[string]any {
	e.t.Helper()
	rows, err := e.db.Query(query, args...)
	if err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}

	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			e.t.Fatalf("query %q: %v", query, err)
		}

		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := values[i].([]byte); ok {
				row[c] = string(b)
			} else {
				row[c] = values[i]
			}
		}

		out = append(out, row)
	}

	if err := rows.Err(); err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}

	return out
}

// row returns the first row of rows, or nil if there is none.
func (e *testEnv) row(query string, args ...any) map[string]any {
	e.t.Helper()
	if rows := e.rows(query, args...); len(rows) > 0 {
		return rows[0]
	}

	return nil
}

// toInt64 reads an id or count from a row map or decoded JSON (int64 or float64).
func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}

	return 0
}

func (e *testEnv) setSetting(key, value string) {
	e.t.Helper()
	e.exec("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
}

// --- fixtures ---------------------------------------------------------------------------

// group creates a group with one active discipline, so its members are schedulable.
func (e *testEnv) group(name string) int64 {
	e.t.Helper()
	e.groups++
	gid := e.insert("INSERT INTO groups (name, color) VALUES (?, ?) RETURNING id", name, fmt.Sprintf("#00000%d", e.groups%10))
	e.discipline(name+" discipline", gid)
	return gid
}

// discipline creates an active discipline linked to the given groups.
func (e *testEnv) discipline(name string, groupIDs ...int64) int64 {
	e.t.Helper()
	e.disciplines++
	did := e.insert("INSERT INTO disciplines (name, abbreviation) VALUES (?, ?) RETURNING id", name, fmt.Sprintf("D%d", e.disciplines))
	for _, gid := range groupIDs {
		e.exec("INSERT INTO discipline_groups (discipline_id, group_id) VALUES (?, ?)", did, gid)
	}

	return did
}

// student creates an active student in the group. joined_at increases with every student,
// so with the default 'back' new-member policy, creation order is queue order.
func (e *testEnv) student(firstName string, groupID int64) int64 {
	e.t.Helper()
	e.students++
	sid := e.insert("INSERT INTO students (first_name, last_name, email) VALUES (?, ?, ?) RETURNING id",
		firstName, "Test", fmt.Sprintf("%s.%d@example.test", strings.ToLower(firstName), e.students))
	joined := time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(e.students) * time.Minute)
	e.exec("INSERT INTO student_groups (student_id, group_id, joined_at) VALUES (?, ?, ?)", sid, groupID, joined.Format(time.DateTime))
	return sid
}

func (e *testEnv) studentEmail(id int64) string {
	e.t.Helper()
	return e.row("SELECT email FROM students WHERE id = ?", id)["email"].(string)
}

func (e *testEnv) instructor(lastName string) int64 {
	e.t.Helper()
	e.instructors++
	return e.insert("INSERT INTO instructors (first_name, last_name, email) VALUES (?, ?, ?) RETURNING id",
		"Instructor", lastName, fmt.Sprintf("instructor%d@example.test", e.instructors))
}

// timetable creates a saved timetable with the given start times; it returns the timetable
// id and the timeslot ids in the order given.
func (e *testEnv) timetable(startTimes ...string) (int64, []int64) {
	e.t.Helper()
	tt := e.insert("INSERT INTO timetables (name, status) VALUES ('Timetable', 'saved') RETURNING id")
	ids := make([]int64, len(startTimes))
	for i, st := range startTimes {
		ids[i] = e.insert("INSERT INTO timeslots (timetable_id, start_time) VALUES (?, ?) RETURNING id", tt, st)
	}

	return tt, ids
}

// timetableGroup links a group to a timetable; position follows call order.
func (e *testEnv) timetableGroup(timetableID, groupID int64, percentage int) {
	e.t.Helper()
	e.exec(`INSERT INTO timetable_groups (timetable_id, group_id, percentage, position)
		VALUES (?, ?, ?, (SELECT COUNT(*) FROM timetable_groups WHERE timetable_id = ?))`,
		timetableID, groupID, percentage, timetableID)
}

// session creates a draft training session; timetableID 0 means none.
func (e *testEnv) session(date string, timetableID int64) int64 {
	e.t.Helper()
	dow, ok := dayOfWeek(date)
	if !ok {
		e.t.Fatalf("bad date %q", date)
	}

	var tt any
	if timetableID != 0 {
		tt = timetableID
	}

	return e.insert("INSERT INTO training_sessions (date, day_of_week, timetable_id) VALUES (?, ?, ?) RETURNING id", date, dow, tt)
}

// assign adds an instructor to a session and returns the slot id.
func (e *testEnv) assign(sessionID, instructorID int64) int64 {
	e.t.Helper()
	return e.insert("INSERT INTO session_slots (session_id, instructor_id) VALUES (?, ?) RETURNING id", sessionID, instructorID)
}

// invitation inserts an invitation directly; groupID 0 makes it a manual one (group_id NULL).
func (e *testEnv) invitation(sessionID, studentID, timeslotID, slotID, groupID int64, status string) int64 {
	e.t.Helper()
	var gid any
	if groupID != 0 {
		gid = groupID
	}

	return e.insert(`INSERT INTO invitations (session_id, student_id, timeslot_id, slot_id, token, group_id, status)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`, sessionID, studentID, timeslotID, slotID, uuid.NewString(), gid, status)
}

func (e *testEnv) preferTimeslots(studentID, timetableID int64, timeslotIDs ...int64) {
	e.t.Helper()
	for _, ts := range timeslotIDs {
		e.exec("INSERT INTO student_preferred_timeslots (student_id, timeslot_id, timetable_id) VALUES (?, ?, ?)", studentID, ts, timetableID)
	}
}

func (e *testEnv) buddies(studentIDs ...int64) int64 {
	e.t.Helper()
	bg := e.insert("INSERT INTO buddy_groups DEFAULT VALUES RETURNING id")
	for _, sid := range studentIDs {
		e.exec("INSERT INTO buddy_group_members (buddy_group_id, student_id) VALUES (?, ?)", bg, sid)
	}

	return bg
}
