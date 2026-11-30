package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// sendInvitations generates the schedule and sends the invitations through the admin API.
func (f *scheduleFixture) sendInvitations() map[string]any {
	f.t.Helper()
	f.generate().status(http.StatusOK)
	return f.admin(http.MethodPost, fmt.Sprintf("/api/sessions/%d/send-invitations", f.sessionID), nil).status(http.StatusOK).object()
}

// invitationOf returns the latest invitation of the named student in the fixture's session.
func (f *scheduleFixture) invitationOf(firstName string) map[string]any {
	f.t.Helper()
	row := f.row(`
		SELECT inv.* FROM invitations inv JOIN students s ON s.id = inv.student_id
		WHERE inv.session_id = ? AND s.first_name = ? ORDER BY inv.id DESC LIMIT 1`, f.sessionID, firstName)
	if row == nil {
		f.t.Fatalf("no invitation for %s", firstName)
	}

	return row
}

func (f *scheduleFixture) tokenOf(firstName string) string {
	f.t.Helper()
	return f.invitationOf(firstName)["token"].(string)
}

func (f *scheduleFixture) invitationAction(firstName, action string, body any) *response {
	f.t.Helper()
	return f.public(http.MethodPost, "/api/invitations/"+f.tokenOf(firstName)+"/"+action, body)
}

func (f *scheduleFixture) statusOf(firstName string) string {
	f.t.Helper()
	return f.invitationOf(firstName)["status"].(string)
}

func (e *testEnv) invitationCount() int64 {
	e.t.Helper()
	return e.row("SELECT COUNT(*) AS n FROM invitations")["n"].(int64)
}

func (e *testEnv) notificationTypes() []string {
	e.t.Helper()
	var out []string
	for _, r := range e.rows("SELECT type FROM notifications ORDER BY id") {
		out = append(out, r["type"].(string))
	}

	return out
}

func (e *testEnv) hasTimer(invitationID int64) bool {
	e.srv.mu.Lock()
	defer e.srv.mu.Unlock()

	_, ok := e.srv.timers[invitationID]
	return ok
}

func (e *testEnv) groupDiscipline(groupID int64) int64 {
	e.t.Helper()
	return toInt64(e.row("SELECT discipline_id FROM discipline_groups WHERE group_id = ?", groupID)["discipline_id"])
}

// invitedPair is a session with one instructor and timeslots 18:00 and 19:00, where A and B
// are invited (A at 18:00) and C and D wait in the same group.
func invitedPair(t *testing.T) (*scheduleFixture, int64) {
	t.Helper()
	f := newScheduleFixture(t, []string{"18:00", "19:00"}, 1)
	g := f.groupIn("Juniors", 100)
	for _, n := range []string{"A", "B", "C", "D"} {
		f.student(n, g)
	}

	f.sendInvitations()
	return f, g
}

// --- viewing ----------------------------------------------------------------------------

func TestGetInvitation(t *testing.T) {
	f, _ := invitedPair(t)
	f.exec("UPDATE training_sessions SET notes = 'Bring a helmet' WHERE id = ?", f.sessionID)
	f.setSetting("club_name", "Test Club")

	got := f.public(http.MethodGet, "/api/invitations/"+f.tokenOf("A"), nil).status(http.StatusOK).object()
	for k, want := range map[string]any{
		"student_name": "A Test", "date": sessionDate, "start_time": "18:00", "notes": "Bring a helmet",
		"status": "invited", "session_status": "invitations_sent", "discipline_name": "",
		"club_name": "Test Club", "locale": "en",
	} {
		if got[k] != want {
			t.Errorf("%s = %#v, want %#v", k, got[k], want)
		}
	}
	if _, err := time.Parse(time.RFC3339, got["expires_at"].(string)); err != nil {
		t.Errorf("expires_at = %v: %v", got["expires_at"], err)
	}

	f.public(http.MethodGet, "/api/invitations/nope", nil).wantError(http.StatusNotFound, "Invitation not found")
}

func TestGetInvitationShowsEffectiveStatus(t *testing.T) {
	f, _ := invitedPair(t)
	f.exec("UPDATE invitations SET invited_at = '2030-01-01 10:00:00'")

	f.pinClock(utc("2030-01-01 13:00:00")) // 3h after invited, default expiry is 2h
	got := f.public(http.MethodGet, "/api/invitations/"+f.tokenOf("A"), nil).status(http.StatusOK).object()
	if got["status"] != "expired" || got["expires_at"] != nil {
		t.Fatalf("status = %v, expires_at = %v; want expired without expires_at", got["status"], got["expires_at"])
	}

	// The stored status is untouched; the expiry timer does that.
	if st := f.statusOf("A"); st != "invited" {
		t.Fatalf("stored status = %s", st)
	}
}

// --- confirming -------------------------------------------------------------------------

func TestConfirmInvitation(t *testing.T) {
	f, g := invitedPair(t)
	discipline := f.groupDiscipline(g)
	invID := toInt64(f.invitationOf("A")["id"])

	res := f.invitationAction("A", "confirm", map[string]any{"discipline_id": discipline}).status(http.StatusOK).object()
	if res["success"] != true {
		t.Fatalf("confirm = %v", res)
	}

	inv := f.invitationOf("A")
	if inv["status"] != "confirmed" || toInt64(inv["discipline_id"]) != discipline || inv["responded_at"] == nil {
		t.Fatalf("invitation after confirm: %v", inv)
	}
	if f.hasTimer(invID) {
		t.Fatal("expiry timer still set after confirm")
	}
	if got := f.notificationTypes(); len(got) != 1 || got[0] != "invitation_confirmed" {
		t.Fatalf("notifications = %v", got)
	}
	if mail := f.mailTo(f.row("SELECT email FROM students WHERE first_name = 'A'")["email"].(string)); len(mail) != 2 {
		t.Fatalf("A got %d emails, want invitation + confirmation", len(mail))
	}

	f.invitationAction("A", "confirm", map[string]any{}).wantError(http.StatusBadRequest, "Invitation already confirmed")
}

func TestConfirmLastSpotNotifiesSessionFull(t *testing.T) {
	f, _ := invitedPair(t)
	f.invitationAction("A", "confirm", map[string]any{}).status(http.StatusOK)
	f.invitationAction("B", "confirm", map[string]any{}).status(http.StatusOK)
	got := f.notificationTypes()
	want := []string{"invitation_confirmed", "invitation_confirmed", "session_full"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("notifications = %v, want %v", got, want)
	}
}

func TestConfirmRejectsDisciplineOfOtherGroup(t *testing.T) {
	f, _ := invitedPair(t)
	other := f.group("Seniors")
	f.invitationAction("A", "confirm", map[string]any{"discipline_id": f.groupDiscipline(other)}).
		wantError(http.StatusBadRequest, "Selected discipline is not available for your group")
	if st := f.statusOf("A"); st != "invited" {
		t.Fatalf("status = %s, want invited", st)
	}
}

// Only null or a missing field means "no discipline"; 0 is just an id that doesn't exist.
func TestConfirmRejectsDisciplineZero(t *testing.T) {
	f, _ := invitedPair(t)
	f.invitationAction("A", "confirm", map[string]any{"discipline_id": 0}).
		wantError(http.StatusBadRequest, "Selected discipline is not available for your group")
	if st := f.statusOf("A"); st != "invited" {
		t.Fatalf("status = %s, want invited", st)
	}
}

// A body that doesn't decode must not confirm without the student's chosen discipline.
func TestConfirmRejectsMalformedBody(t *testing.T) {
	for name, body := range map[string]any{
		"empty":        "",
		"invalid json": "{",
		"string id":    map[string]any{"discipline_id": "3"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := invitedPair(t)
			f.invitationAction("A", "confirm", body).wantError(http.StatusBadRequest, "Invalid JSON body")
			if st := f.statusOf("A"); st != "invited" {
				t.Fatalf("status = %s, want invited", st)
			}
		})
	}
}

func TestInvitationActionsRefusedWhenClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, f *scheduleFixture)
		action string
		msg    string
	}{
		{"unknown token", nil, "", "Invitation not found"},
		{"expired", func(t *testing.T, f *scheduleFixture) {
			f.exec("UPDATE invitations SET invited_at = '2030-01-01 10:00:00'")
			f.pinClock(utc("2030-01-01 12:00:01"))
		}, "confirm", "This invitation has expired"},
		{"slot started", func(t *testing.T, f *scheduleFixture) {
			f.pinClock(utc(sessionDate + " 17:00:00")) // 18:00 Amsterdam
		}, "decline", "This time slot has already started"},
		{"session completed", func(t *testing.T, f *scheduleFixture) {
			f.exec("UPDATE training_sessions SET status = 'completed'")
		}, "confirm", "This session has already passed"},
		{"cancel before confirming", nil, "cancel", "Cannot cancel — invitation is invited"},
		{"decline after declining", func(t *testing.T, f *scheduleFixture) {
			f.invitationAction("A", "decline", nil).status(http.StatusOK)
		}, "decline", "Invitation already declined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := invitedPair(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}

			if tc.action == "" {
				f.public(http.MethodPost, "/api/invitations/unknown/confirm", map[string]any{}).wantError(http.StatusNotFound, tc.msg)
				return
			}

			before := f.statusOf("A")
			f.invitationAction("A", tc.action, map[string]any{}).wantError(http.StatusBadRequest, tc.msg)
			if after := f.statusOf("A"); after != before {
				t.Fatalf("status changed from %s to %s", before, after)
			}
		})
	}
}

// --- declining (which replacements are chosen: replacement_test.go) ----------------------

func TestDeclineInvitesReplacement(t *testing.T) {
	f, g := invitedPair(t)
	declined := f.invitationOf("A")

	f.invitationAction("A", "decline", nil).status(http.StatusOK)
	if st := f.statusOf("A"); st != "declined" {
		t.Fatalf("A status = %s", st)
	}
	if f.hasTimer(toInt64(declined["id"])) {
		t.Fatal("declined invitation still has an expiry timer")
	}

	c := f.invitationOf("C")
	if c["status"] != "invited" || toInt64(c["group_id"]) != g {
		t.Fatalf("replacement invitation: %v, want C (first in queue) invited", c)
	}
	if c["timeslot_id"] != declined["timeslot_id"] || c["slot_id"] != declined["slot_id"] {
		t.Fatal("replacement did not take the vacated spot")
	}
	if !f.hasTimer(toInt64(c["id"])) {
		t.Fatal("replacement has no expiry timer")
	}
	if len(f.mailTo(f.row("SELECT email FROM students WHERE first_name = 'C'")["email"].(string))) != 1 {
		t.Fatal("replacement was not emailed")
	}

	var log map[string]any
	json.Unmarshal([]byte(c["decision_log"].(string)), &log)
	for k, want := range map[string]any{
		"trigger": "replacement", "replaced_student": "A Test", "replacement_reason": "invited",
		"same_group_match": true, "group_name": "Juniors",
	} {
		if log[k] != want {
			t.Errorf("decision_log[%s] = %v, want %v", k, log[k], want)
		}
	}
	if got := f.notificationTypes(); len(got) != 1 || got[0] != "invitation_declined" {
		t.Fatalf("notifications = %v", got)
	}

	// The next decline moves on to D; A, who declined, is not invited again.
	f.invitationAction("C", "decline", nil).status(http.StatusOK)
	if st := f.statusOf("D"); st != "invited" {
		t.Fatalf("D status = %s, want invited", st)
	}

	before := f.invitationCount()
	f.invitationAction("D", "decline", nil).status(http.StatusOK)
	if f.invitationCount() != before {
		t.Fatal("a replacement was invited, want none left")
	}
}

// --- cancelling a confirmed invitation --------------------------------------------------

func TestCancelConfirmedInvitation(t *testing.T) {
	f, _ := invitedPair(t)
	f.invitationAction("A", "confirm", map[string]any{}).status(http.StatusOK)
	f.invitationAction("B", "confirm", map[string]any{}).status(http.StatusOK)
	aEmail := f.row("SELECT email FROM students WHERE first_name = 'A'")["email"].(string)

	f.invitationAction("A", "cancel", nil).status(http.StatusOK)
	if st := f.statusOf("A"); st != "cancelled" {
		t.Fatalf("A status = %s", st)
	}
	if st := f.statusOf("C"); st != "invited" {
		t.Fatalf("C status = %s, want invited as replacement", st)
	}
	if n := len(f.mailTo(aEmail)); n != 3 {
		t.Fatalf("A got %d emails, want invitation, confirmation and cancellation", n)
	}

	got := strings.Join(f.notificationTypes(), ",")
	want := "invitation_confirmed,invitation_confirmed,session_full,invitation_cancelled,session_no_longer_full"
	if got != want {
		t.Fatalf("notifications = %s, want %s", got, want)
	}

	var log map[string]any
	json.Unmarshal([]byte(f.invitationOf("C")["decision_log"].(string)), &log)
	if log["replacement_reason"] != "confirmed" {
		t.Fatalf("replacement_reason = %v, want the status at cancel time", log["replacement_reason"])
	}
}

// --- logging ----------------------------------------------------------------------------

// wantLines asserts that got contains each line, in order.
func wantLines(t *testing.T, got string, lines ...string) {
	t.Helper()
	rest := got
	for _, l := range lines {
		i := strings.Index(rest, l)
		if i < 0 {
			t.Fatalf("log is missing %q (or it is out of order); log:\n%s", l, got)
		}

		rest = rest[i+len(l):]
	}
}

func TestInvitationChangesAreLogged(t *testing.T) {
	f, _ := invitedPair(t)
	a, b := f.invitationOf("A"), f.invitationOf("B")
	logs := captureLog(t)

	f.invitationAction("B", "confirm", map[string]any{}).status(http.StatusOK)
	wantLines(t, logs.take(),
		fmt.Sprintf("invite: invitation %d confirmed: student %d, session %d\n", b["id"], b["student_id"], f.sessionID),
		"api: 192.0.2.1 POST /api/invitations/{token}/confirm 200 ",
	)

	// The replacement is logged after the change that vacated the spot.
	f.invitationAction("A", "decline", nil).status(http.StatusOK)
	c := f.invitationOf("C")
	wantLines(t, logs.take(),
		fmt.Sprintf("invite: invitation %d declined: student %d, session %d\n", a["id"], a["student_id"], f.sessionID),
		fmt.Sprintf("invite: invitation %d invited as replacement for invitation %d (session %d timeslot %d slot %d): student %d, group %d\n",
			c["id"], a["id"], f.sessionID, a["timeslot_id"], a["slot_id"], c["student_id"], c["group_id"]),
		"api: 192.0.2.1 POST /api/invitations/{token}/decline 200 ",
	)

	f.invitationAction("B", "cancel", nil).status(http.StatusOK)
	wantLines(t, logs.take(),
		fmt.Sprintf("invite: invitation %d cancelled by the student: student %d, session %d\n", b["id"], b["student_id"], f.sessionID),
		"invite: invitation ", // D replaces B
		"api: 192.0.2.1 POST /api/invitations/{token}/cancel 200 ",
	)

	// Everyone has had a turn now, so declining leaves the spot empty.
	f.invitationAction("C", "decline", nil).status(http.StatusOK)
	wantLines(t, logs.take(),
		fmt.Sprintf("invite: no replacement for invitation %d (session %d timeslot %d slot %d): no eligible student\n",
			c["id"], f.sessionID, c["timeslot_id"], c["slot_id"]),
	)
}

func TestSkippedExpiryIsLogged(t *testing.T) {
	f, _ := invitedPair(t)
	a := toInt64(f.invitationOf("A")["id"])
	f.invitationAction("A", "confirm", map[string]any{}).status(http.StatusOK)
	logs := captureLog(t)

	f.expire(a)
	wantLines(t, logs.take(), fmt.Sprintf("invite: invitation %d not expired: it is confirmed\n", a))
}

// --- failed emails ----------------------------------------------------------------------

// failedPair is invitedPair where the invitation emails to A (18:00) and B (19:00) fail.
// It waits until both invitations are email_failed.
func failedPair(t *testing.T) *scheduleFixture {
	t.Helper()
	f := newScheduleFixture(t, []string{"18:00", "19:00"}, 1)
	g := f.groupIn("Juniors", 100)
	for _, n := range []string{"A", "B", "C", "D"} {
		id := f.student(n, g)
		if n == "A" || n == "B" {
			f.failMailTo(f.studentEmail(id), true)
		}
	}

	f.sendInvitations()
	f.waitForStatus("A", "email_failed")
	f.waitForStatus("B", "email_failed")
	return f
}

// waitForStatus waits until the named student's invitation has the stored status: a failed
// email is reported on another goroutine.
func (f *scheduleFixture) waitForStatus(firstName, want string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for st := f.statusOf(firstName); st != want; st = f.statusOf(firstName) {
		if time.Now().After(deadline) {
			f.t.Fatalf("status of %s = %s, want %s", firstName, st, want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func (f *scheduleFixture) adminInvitationOf(firstName string) map[string]any {
	f.t.Helper()
	id := toInt64(f.invitationOf(firstName)["id"])
	for _, inv := range f.admin(http.MethodGet, sessionPath(f.sessionID), nil).status(http.StatusOK).object()["invitations"].([]any) {
		if m := inv.(map[string]any); toInt64(m["id"]) == id {
			return m
		}
	}

	f.t.Fatalf("session has no invitation for %s", firstName)
	return nil
}

func TestFailedInvitationEmail(t *testing.T) {
	f := failedPair(t)
	a := f.invitationOf("A")
	id := toInt64(a["id"])

	// The spot stays taken, without an expiry: the student never got the email.
	if f.hasTimer(id) {
		t.Fatal("timer still running")
	}
	if n := f.invitationCount(); n != 2 {
		t.Fatalf("%d invitations, want 2: no replacement for a failed email", n)
	}

	got := f.adminInvitationOf("A")
	if got["status"] != "email_failed" || got["expires_at"] != nil {
		t.Fatalf("admin view: status = %v, expires_at = %v", got["status"], got["expires_at"])
	}

	// To the student it looks unsent, and it can't be answered.
	pub := f.public(http.MethodGet, "/api/invitations/"+f.tokenOf("A"), nil).status(http.StatusOK).object()
	if pub["status"] != "scheduled" || pub["expires_at"] != nil {
		t.Fatalf("student view: status = %v, expires_at = %v", pub["status"], pub["expires_at"])
	}

	f.invitationAction("A", "confirm", map[string]any{}).status(http.StatusBadRequest)
	f.invitationAction("A", "decline", nil).status(http.StatusBadRequest)
	if st := f.statusOf("A"); st != "email_failed" {
		t.Fatalf("status = %s after answering, want email_failed", st)
	}
}

func TestResendInvitationEmail(t *testing.T) {
	f := failedPair(t)
	a := f.invitationOf("A")
	id := toInt64(a["id"])
	email := f.studentEmail(toInt64(a["student_id"]))
	path := sessionPath(f.sessionID, "invitations", fmt.Sprint(id), "resend")
	f.exec("UPDATE invitations SET invited_at = '2000-01-01 00:00:00' WHERE id = ?", id)

	// Failing again leaves it email_failed.
	f.admin(http.MethodPost, path, nil).status(http.StatusOK)
	f.waitForStatus("A", "email_failed")

	f.failMailTo(email, false)
	f.admin(http.MethodPost, path, nil).status(http.StatusOK)
	a = f.invitationOf("A")
	if a["status"] != "invited" || !f.hasTimer(id) || len(f.mailTo(email)) != 1 {
		t.Fatalf("after resend: status = %v, timer = %v, %d emails", a["status"], f.hasTimer(id), len(f.mailTo(email)))
	}
	if a["invited_at"] == "2000-01-01 00:00:00" {
		t.Fatal("invited_at not reset: the student gets a full expiry period")
	}
	if got := f.adminInvitationOf("A"); got["status"] != "invited" || got["expires_at"] == nil {
		t.Fatalf("admin view: status = %v, expires_at = %v", got["status"], got["expires_at"])
	}

	f.admin(http.MethodPost, path, nil).wantError(http.StatusBadRequest, "Only invitations whose email failed can be resent")
	if n := len(f.mailTo(email)); n != 1 {
		t.Fatalf("%d emails, want 1", n)
	}
}

func TestResendInvitationEmailRejected(t *testing.T) {
	f := failedPair(t)
	id := toInt64(f.invitationOf("A")["id"])
	other := f.session("2099-01-01", f.timetable)

	f.wantRejected(
		notFound(http.MethodPost, sessionPath(999999, "invitations", fmt.Sprint(id), "resend"), nil, "Training session not found"),
		notFound(http.MethodPost, sessionPath(f.sessionID, "invitations", "999999", "resend"), nil, "Invitation not found"),
		notFound(http.MethodPost, sessionPath(f.sessionID, "invitations", "x", "resend"), nil, "Invitation not found"),
		notFound(http.MethodPost, sessionPath(999999, "resend-failed-invitations"), nil, "Training session not found"),
		rejected{http.MethodPost, sessionPath(other, "invitations", fmt.Sprint(id), "resend"), nil, http.StatusBadRequest,
			"Invitation emails can only be resent while the session's invitations are out"},
		rejected{http.MethodPost, sessionPath(other, "resend-failed-invitations"), nil, http.StatusBadRequest,
			"Invitation emails can only be resent while the session's invitations are out"},
	)

	f.exec("UPDATE training_sessions SET status = 'invitations_sent' WHERE id = ?", other)
	f.admin(http.MethodPost, sessionPath(other, "invitations", fmt.Sprint(id), "resend"), nil).
		wantError(http.StatusNotFound, "Invitation not found")

	f.pinClock(slotTime(t, f, "18:00"))
	f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(id), "resend"), nil).
		wantError(http.StatusBadRequest, "This time slot has already started")
}

// slotTime is the start of the fixture session's slot at startTime, in the club's zone.
func slotTime(t *testing.T, f *scheduleFixture, startTime string) time.Time {
	t.Helper()
	start, ok := slotStart(sessionDate, startTime, clubLocation(f.db))
	if !ok {
		t.Fatalf("bad slot %s %s", sessionDate, startTime)
	}

	return start
}

func TestResendFailedInvitations(t *testing.T) {
	f := failedPair(t)
	for _, n := range []string{"A", "B"} {
		f.failMailTo(f.studentEmail(f.studentID(n)), false)
	}

	// A's slot has started, so only B's email goes out.
	f.pinClock(slotTime(t, f, "18:00"))
	got := f.admin(http.MethodPost, sessionPath(f.sessionID, "resend-failed-invitations"), nil).status(http.StatusOK).object()
	if got["sent"] != float64(1) || f.statusOf("A") != "email_failed" || f.statusOf("B") != "invited" {
		t.Fatalf("sent = %v, A %s, B %s; want 1, email_failed, invited", got["sent"], f.statusOf("A"), f.statusOf("B"))
	}

	got = f.admin(http.MethodPost, sessionPath(f.sessionID, "resend-failed-invitations"), nil).status(http.StatusOK).object()
	if got["sent"] != float64(0) {
		t.Fatalf("sent = %v, want 0", got["sent"])
	}
}

// Resending all failed emails leaves invitations whose email went out alone, even when the
// resent emails fail again.
func TestResendFailedInvitationsSkipsSent(t *testing.T) {
	f := newScheduleFixture(t, []string{"18:00", "19:00"}, 1)
	g := f.groupIn("Juniors", 100)
	f.failMailTo(f.studentEmail(f.student("A", g)), true)
	b := f.studentEmail(f.student("B", g))
	f.sendInvitations()
	f.waitForStatus("A", "email_failed")

	got := f.admin(http.MethodPost, sessionPath(f.sessionID, "resend-failed-invitations"), nil).status(http.StatusOK).object()
	if got["sent"] != float64(1) {
		t.Fatalf("sent = %v, want 1", got["sent"])
	}

	f.waitForStatus("A", "email_failed")
	if st := f.statusOf("B"); st != "invited" || len(f.mailTo(b)) != 1 {
		t.Fatalf("B: status = %s, %d emails; want invited and 1", st, len(f.mailTo(b)))
	}
}

// Withdrawing an invitation the student never got sends no cancellation email either.
func TestWithdrawFailedInvitation(t *testing.T) {
	f := failedPair(t)
	a := f.invitationOf("A")
	email := f.studentEmail(toInt64(a["student_id"]))
	f.failMailTo(email, false)

	f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(a["id"]), "withdraw"), nil).status(http.StatusOK)
	if st := f.statusOf("A"); st != "withdrawn" || len(f.mailTo(email)) != 0 {
		t.Fatalf("status = %s, %d emails; want withdrawn and none", st, len(f.mailTo(email)))
	}

	// Cancelling the session doesn't count B: they never knew about it.
	got := f.admin(http.MethodPost, sessionPath(f.sessionID, "cancel"), nil).status(http.StatusOK).object()
	if got["cancelled_invitations"] != float64(0) || f.statusOf("B") != "withdrawn" {
		t.Fatalf("cancelled_invitations = %v, B %s", got["cancelled_invitations"], f.statusOf("B"))
	}
}

func TestFailedInvitationEmailIsLogged(t *testing.T) {
	f := failedPair(t)
	a := f.invitationOf("A")
	id := toInt64(a["id"])
	logs := captureLog(t)

	// A failure reported after the invitation changed leaves it as it is.
	f.srv.invitationEmailDone(id, errors.New("test: send failed"))
	wantLines(t, logs.take(), fmt.Sprintf("invite: invitation %d email failed: left email_failed\n", id))

	f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(id), "resend"), nil).status(http.StatusOK)
	got := waitForLog(t, logs, fmt.Sprintf("invite: invitation %d email failed: student", id))
	wantLines(t, got,
		fmt.Sprintf("invite: invitation %d email resent: student %d, session %d\n", id, a["student_id"], f.sessionID),
		fmt.Sprintf("invite: invitation %d email failed: student %d, session %d\n", id, a["student_id"], f.sessionID),
	)
}

// The sessions list shows failed emails, and is told when their number changes.
func TestFailedInvitationEmailCounts(t *testing.T) {
	f := failedPair(t)
	if got := f.admin(http.MethodGet, "/api/sessions", nil).status(http.StatusOK).array()[0]["email_failed_count"]; got != 2.0 {
		t.Fatalf("email_failed_count = %v, want 2", got)
	}

	sc := f.openStream("/api/sessions/events", f.cookie)
	wantCounts := func(step string, failed, sending int) {
		t.Helper()
		want := fmt.Sprintf(`"email_failed_count":%d,"invitation_count":2,"sending_count":%d`, failed, sending)
		if ev, data := readEvent(t, sc); ev != "session_counts_updated" || !strings.Contains(data, want) {
			t.Fatalf("%s: event %q data %s, want %s", step, ev, data, want)
		}
	}

	f.failMailTo(f.studentEmail(f.studentID("A")), false)
	f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(f.invitationOf("A")["id"]), "resend"), nil).status(http.StatusOK)
	wantCounts("A resent", 1, 1)
	wantCounts("A sent", 1, 0)

	// B fails again in the background.
	f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(f.invitationOf("B")["id"]), "resend"), nil).status(http.StatusOK)
	wantCounts("B resent", 0, 1)
	wantCounts("B failed again", 1, 0)
}

// markSending puts the named student's invitation back to sending, as if its email were
// still waiting to go out, without the expiry timer it doesn't have then.
func (f *scheduleFixture) markSending(firstName string) int64 {
	f.t.Helper()
	id := toInt64(f.invitationOf(firstName)["id"])
	f.exec("UPDATE invitations SET status = 'sending' WHERE id = ?", id)

	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()

	f.srv.cancelInvitationExpiry(id)
	return id
}

// An invitation is sending until the mail server has accepted its email. Meanwhile the
// student sees it as invited, and it doesn't expire: its expiry period starts once the email
// has gone out.
func TestSendingInvitation(t *testing.T) {
	f, _ := invitedPair(t)
	if st := f.statusOf("A"); st != "invited" {
		t.Fatalf("after sending: status = %s, want invited", st)
	}

	id := f.markSending("A")
	studentID := f.invitationOf("A")["student_id"]
	if got := f.adminInvitationOf("A"); got["status"] != "sending" || got["expires_at"] != nil {
		t.Fatalf("admin view while sending: status = %v, expires_at = %v", got["status"], got["expires_at"])
	}
	if got := f.admin(http.MethodGet, "/api/sessions", nil).status(http.StatusOK).array()[0]["sending_count"]; got != 1.0 {
		t.Fatalf("while sending: sending_count = %v, want 1", got)
	}
	if got := f.admin(http.MethodGet, fmt.Sprintf("/api/students/%d/invitations", studentID), nil).status(http.StatusOK).array(); len(got) != 1 || got[0]["status"] != "sending" {
		t.Fatalf("student's active invitations while sending: %v", got)
	}

	pub := f.public(http.MethodGet, "/api/invitations/"+f.tokenOf("A"), nil).status(http.StatusOK).object()
	if pub["status"] != "invited" || pub["expires_at"] != nil {
		t.Fatalf("student view while sending: status = %v, expires_at = %v", pub["status"], pub["expires_at"])
	}

	// Long past the expiry period counted from when it was queued, it still hasn't expired.
	f.exec("UPDATE invitations SET invited_at = '2030-01-01 10:00:00' WHERE id = ?", id)
	f.pinClock(utc("2030-01-01 13:00:00")) // 3h later, default expiry is 2h
	f.expire(id)
	if got := f.adminInvitationOf("A"); got["status"] != "sending" {
		t.Fatalf("admin view 3h after queueing: status = %v, want sending", got["status"])
	}

	// The period starts once the email has gone out.
	sc := f.openStream("/api/sessions/events", f.cookie)
	f.srv.invitationEmailDone(id, nil)
	a := f.invitationOf("A")
	if a["status"] != "invited" || a["invited_at"] != "2030-01-01 13:00:00" || !f.hasTimer(id) {
		t.Fatalf("after the send: status = %v, invited_at = %v, timer = %v", a["status"], a["invited_at"], f.hasTimer(id))
	}
	if got := f.adminInvitationOf("A"); got["expires_at"] != "2030-01-01T15:00:00Z" {
		t.Fatalf("after the send: expires_at = %v, want 2h after the send", got["expires_at"])
	}
	if ev, data := readEvent(t, sc); ev != "session_counts_updated" || !strings.Contains(data, `"sending_count":0`) {
		t.Fatalf("after the send: event %q data %s", ev, data)
	}
}

// A sending invitation whose slot starts can no longer be answered, and is invalidated as
// soon as its email has gone out: its expiry timer fires at once.
func TestSendingInvitationSlotStarts(t *testing.T) {
	f, _ := invitedPair(t)
	id := f.markSending("A")
	f.pinClock(slotTime(t, f, "18:00"))

	if got := f.adminInvitationOf("A"); got["status"] != "invalidated" {
		t.Fatalf("admin view after the slot started: status = %v", got["status"])
	}
	f.invitationAction("A", "confirm", map[string]any{}).wantError(http.StatusBadRequest, "This time slot has already started")

	// Its deadline, the slot start, has passed. Timers run on the real clock, so fire it here.
	f.srv.invitationEmailDone(id, nil)
	if !f.hasTimer(id) {
		t.Fatal("no expiry timer after the send")
	}

	f.expire(id)
	if st := f.statusOf("A"); st != "invalidated" {
		t.Fatalf("status = %s, want invalidated", st)
	}
}

// Rescheduling the expiry timers (after a settings change) leaves sending invitations
// without one.
func TestSendingInvitationHasNoTimer(t *testing.T) {
	f, _ := invitedPair(t)
	a := f.markSending("A")

	f.srv.mu.Lock()
	f.srv.rehydrateTimers()
	f.srv.mu.Unlock()
	if f.hasTimer(a) {
		t.Fatal("the sending invitation got an expiry timer")
	}
}

// The email may arrive before the server hears it was accepted, so a sending invitation can
// be answered; the late news of the send leaves the answer alone.
func TestSendingInvitationCanBeAnswered(t *testing.T) {
	f, _ := invitedPair(t)
	a, b := f.markSending("A"), f.markSending("B")

	f.invitationAction("A", "confirm", map[string]any{}).status(http.StatusOK)
	f.invitationAction("B", "decline", nil).status(http.StatusOK)
	f.srv.invitationEmailDone(a, nil)
	f.srv.invitationEmailDone(b, errors.New("test: send failed"))
	if sa, sb := f.statusOf("A"), f.statusOf("B"); sa != "confirmed" || sb != "declined" {
		t.Fatalf("A %s, B %s; want confirmed, declined", sa, sb)
	}
}

// Withdrawing an invitation whose email is still waiting tells the student only once the
// invitation email has gone out, and not at all if it fails.
func TestWithdrawWhileInvitationEmailWaits(t *testing.T) {
	f, _ := invitedPair(t)
	f.exec("UPDATE invitations SET status = 'sending'")

	a, b := f.invitationOf("A"), f.invitationOf("B")
	emailA, emailB := f.studentEmail(toInt64(a["student_id"])), f.studentEmail(toInt64(b["student_id"]))
	for _, inv := range []map[string]any{a, b} {
		f.admin(http.MethodPost, sessionPath(f.sessionID, "invitations", fmt.Sprint(inv["id"]), "withdraw"), nil).status(http.StatusOK)
	}
	if n, m := len(f.mailTo(emailA)), len(f.mailTo(emailB)); n != 1 || m != 1 {
		t.Fatalf("emails after withdrawing: A %d, B %d; want only the invitations", n, m)
	}

	f.srv.invitationEmailDone(toInt64(a["id"]), nil)
	mail := f.mailTo(emailA)
	if len(mail) != 2 || !strings.Contains(mail[1].Subject, "Withdrawn") {
		t.Fatalf("A's emails after their invitation went out: %v; want the withdrawal last", mail)
	}

	f.srv.invitationEmailDone(toInt64(b["id"]), errors.New("test: send failed"))
	if n := len(f.mailTo(emailB)); n != 1 || f.statusOf("B") != "withdrawn" {
		t.Fatalf("B: %d emails, status %s; want no withdrawal email and still withdrawn", n, f.statusOf("B"))
	}
}

// Invitation emails still waiting when the server stopped were lost with the mailer's queue.
func TestStartFailsUnsentInvitations(t *testing.T) {
	f, _ := invitedPair(t)
	a := toInt64(f.invitationOf("A")["id"])
	f.exec("UPDATE invitations SET status = 'sending' WHERE id = ?", a)
	logs := captureLog(t)

	f.srv.Start()
	if st := f.statusOf("A"); st != "email_failed" || f.hasTimer(a) {
		t.Fatalf("A: status = %s, timer = %v; want email_failed without a timer", st, f.hasTimer(a))
	}
	if st := f.statusOf("B"); st != "invited" || !f.hasTimer(toInt64(f.invitationOf("B")["id"])) {
		t.Fatalf("B: status = %s; want invited with its timer", st)
	}

	wantLines(t, logs.take(),
		"invite: 1 invitation email(s) were not sent before the server stopped\n",
		fmt.Sprintf("invite: invitation %d email failed: student ", a),
	)
}
