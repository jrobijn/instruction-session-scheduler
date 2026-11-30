package server

import (
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/email"
	"github.com/jrobijn/instruction-session-scheduler/backend/internal/httpx"
)

// invitationDetails is an invitation with the session, student, timeslot and discipline
// details the invitation actions need. Load it with selectInvitationDetails.
type invitationDetails struct {
	ID             int64   `db:"id"`
	SessionID      int64   `db:"session_id"`
	StudentID      int64   `db:"student_id"`
	TimeslotID     int64   `db:"timeslot_id"`
	SlotID         int64   `db:"slot_id"`
	GroupID        *int64  `db:"group_id"`
	Token          string  `db:"token"`
	Status         string  `db:"status"`
	InvitedAt      string  `db:"invited_at"`
	SessionDate    string  `db:"session_date"`
	SessionStatus  string  `db:"session_status"`
	SessionNotes   *string `db:"session_notes"`
	StudentName    string  `db:"student_name"`
	StudentEmail   string  `db:"student_email"`
	StartTime      string  `db:"start_time"`
	DisciplineName string  `db:"discipline_name"` // "" when the invitation has no discipline
}

// selectInvitationDetails selects invitationDetails rows, for invitationByID and invitationByToken.
const selectInvitationDetails = `
	SELECT inv.id, inv.session_id, inv.student_id, inv.timeslot_id, inv.slot_id, inv.group_id,
		inv.token, inv.status, inv.invited_at,
		ts.date AS session_date, ts.status AS session_status, ts.notes AS session_notes,
		s.first_name || ' ' || s.last_name AS student_name, s.email AS student_email,
		tslot.start_time, COALESCE(d.name, '') AS discipline_name
	FROM invitations inv
	JOIN training_sessions ts ON ts.id = inv.session_id
	JOIN students s ON s.id = inv.student_id
	JOIN timeslots tslot ON tslot.id = inv.timeslot_id
	LEFT JOIN disciplines d ON d.id = inv.discipline_id`

// invitationByID loads the invitation with the given id.
func invitationByID(q db.Querier, id int64) (invitationDetails, bool, error) {
	return db.One[invitationDetails](q, selectInvitationDetails+`
		WHERE inv.id = ?`, id)
}

// invitationByToken loads the invitation with the given public token.
func invitationByToken(q db.Querier, token string) (invitationDetails, bool, error) {
	return db.One[invitationDetails](q, selectInvitationDetails+`
		WHERE inv.token = ?`, token)
}

func (i invitationDetails) timing() invitationTiming {
	return invitationTiming{Status: i.Status, InvitedAt: i.InvitedAt, SessionDate: i.SessionDate, StartTime: i.StartTime}
}

// vacated describes the spot this invitation leaves open, for findAndInviteReplacement.
func (i invitationDetails) vacated() vacatedSpot {
	return vacatedSpot{
		SessionID: i.SessionID, SessionDate: i.SessionDate, TimeslotID: i.TimeslotID, SlotID: i.SlotID,
		InvitationID: i.ID, GroupID: i.GroupID, StudentID: i.StudentID, Status: i.Status,
	}
}

// PublicInvitation is an invitation as shown to the invited student.
type PublicInvitation struct {
	StudentName    string     `json:"student_name"`
	Date           string     `json:"date"`
	StartTime      string     `json:"start_time"`
	Notes          *string    `json:"notes"`
	Status         string     `json:"status"` // effective status, see effectiveStatus
	SessionStatus  string     `json:"session_status"`
	DisciplineName string     `json:"discipline_name"`
	ClubName       string     `json:"club_name"`
	Locale         string     `json:"locale"`
	ExpiresAt      *time.Time `json:"expires_at"`
}

func (s *Server) invitationRoutes() {
	s.publicRoute("GET /api/invitations/{token}", func(w http.ResponseWriter, r *http.Request) error {
		inv, found, err := invitationByToken(s.db, r.PathValue("token"))
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Invitation not found")
			return nil
		}

		minutes, loc := expiryMinutes(s.db), clubLocation(s.db)
		timing := inv.timing()
		status := effectiveStatus(timing, minutes, loc, s.now())

		var expiresAt *time.Time
		if status == "invited" {
			if d, ok := invitationDeadline(timing.InvitedAt, timing.SessionDate, timing.StartTime, minutes, loc); ok {
				d = d.UTC()
				expiresAt = &d
			}
		}

		// To the student, an invitation whose email failed is one that hasn't been sent yet,
		// and one whose email is still being sent is invited, without a deadline yet.
		switch status {
		case "email_failed":
			status = "scheduled"
		case "sending":
			status = "invited"
		}

		httpx.OK(w, PublicInvitation{
			StudentName:    inv.StudentName,
			Date:           inv.SessionDate,
			StartTime:      inv.StartTime,
			Notes:          inv.SessionNotes,
			Status:         status,
			SessionStatus:  inv.SessionStatus,
			DisciplineName: inv.DisciplineName,
			ClubName:       clubName(s.db),
			Locale:         emailLocale(s.db),
			ExpiresAt:      expiresAt,
		})
		return nil
	})

	s.publicRoute("POST /api/invitations/{token}/confirm", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			DisciplineID *int64 `json:"discipline_id"` // null or missing: none chosen
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		inv, found, err := invitationByToken(s.db, r.PathValue("token"))
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Invitation not found")
			return nil
		}

		if inv.SessionStatus == "completed" {
			httpx.Error(w, http.StatusBadRequest, "This session has already passed")
			return nil
		}

		// sending: the email may well have arrived before the server heard it was accepted.
		if inv.Status != "invited" && inv.Status != "sending" {
			httpx.Error(w, http.StatusBadRequest, fmt.Sprintf("Invitation already %s", inv.Status))
			return nil
		}

		if reason, expired := s.invitationExpired(inv); expired {
			httpx.Error(w, http.StatusBadRequest, reason)
			return nil
		}

		invID, sessionID := inv.ID, inv.SessionID

		// The discipline must belong to the invitation's group, or for manual invitations
		// (no group) to the student's current group.
		if in.DisciplineID != nil {
			if _, found, err := db.One[int](s.db, `
				SELECT 1 FROM discipline_groups
				WHERE discipline_id = ?
				  AND group_id = COALESCE(?, (SELECT group_id FROM student_groups WHERE student_id = ?))`,
				*in.DisciplineID, inv.GroupID, inv.StudentID); err != nil {
				return err
			} else if !found {
				httpx.Error(w, http.StatusBadRequest, "Selected discipline is not available for your group")
				return nil
			}
		}

		// Loaded before confirming, so a failed lookup changes nothing.
		var discName, discAbbr *string
		if in.DisciplineID != nil {
			d, found, err := s.getDiscipline(*in.DisciplineID)
			if err != nil {
				return err
			}
			if found {
				discName, discAbbr = &d.Name, &d.Abbreviation
			}
		}

		if _, err := s.db.Exec("UPDATE invitations SET status = 'confirmed', discipline_id = ?, responded_at = datetime('now') WHERE id = ?", in.DisciplineID, invID); err != nil {
			return err
		}

		log.Printf("invite: invitation %d confirmed: student %d, session %d", invID, inv.StudentID, sessionID)
		s.cancelInvitationExpiry(invID)

		s.broadcastSessionInvitation(sessionID, invID, map[string]any{
			"status": "confirmed", "discipline_name": discName, "discipline_abbreviation": discAbbr,
		})
		s.broadcastInvitation(inv.Token, "confirmed")
		s.broadcastSessionCounts(sessionID)

		s.notifyInvitation("invitation_confirmed", inv)

		// The confirmation is saved; a failed check only costs the "session full" notification.
		if full, err := s.sessionFull(sessionID); err != nil {
			log.Printf("notify: session full %d: %v", sessionID, err)
		} else if full {
			s.notifySession("session_full", sessionID, inv.SessionDate)
		}

		var disciplineName string
		if discName != nil {
			disciplineName = *discName
		}

		s.mailer.SendConfirmation(email.SessionParams{
			To: inv.StudentEmail, StudentName: inv.StudentName, Date: inv.SessionDate,
			StartTime: inv.StartTime, DisciplineName: disciplineName, ClubName: clubName(s.db), Locale: emailLocale(s.db),
		}, inv.Token)

		httpx.OK(w, map[string]any{"success": true, "message": "Your attendance has been confirmed!"})
		return nil
	})

	s.publicRoute("POST /api/invitations/{token}/decline", func(w http.ResponseWriter, r *http.Request) error {
		inv, found, err := invitationByToken(s.db, r.PathValue("token"))
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Invitation not found")
			return nil
		}

		if inv.SessionStatus == "completed" {
			httpx.Error(w, http.StatusBadRequest, "This session has already passed")
			return nil
		}

		// sending: the email may well have arrived before the server heard it was accepted.
		if inv.Status != "invited" && inv.Status != "sending" {
			httpx.Error(w, http.StatusBadRequest, fmt.Sprintf("Invitation already %s", inv.Status))
			return nil
		}

		if reason, expired := s.invitationExpired(inv); expired {
			httpx.Error(w, http.StatusBadRequest, reason)
			return nil
		}

		invID, sessionID := inv.ID, inv.SessionID
		err = s.inTx(func(t *txn) error {
			if _, err := t.q.Exec("UPDATE invitations SET status = 'declined', responded_at = datetime('now') WHERE id = ?", invID); err != nil {
				return err
			}

			t.afterCommit(func(s *Server) {
				log.Printf("invite: invitation %d declined: student %d, session %d", invID, inv.StudentID, sessionID)
				s.cancelInvitationExpiry(invID)
				s.broadcastSessionInvitation(sessionID, invID, map[string]any{"status": "declined"})
				s.broadcastInvitation(inv.Token, "declined")
				s.broadcastSessionCounts(sessionID)
				s.notifyInvitation("invitation_declined", inv)
			})

			_, err := t.findAndInviteReplacement(inv.vacated())
			return err
		})
		if err != nil {
			return err
		}

		httpx.OK(w, map[string]any{"success": true, "message": "Your decline has been recorded."})
		return nil
	})

	s.publicRoute("POST /api/invitations/{token}/cancel", func(w http.ResponseWriter, r *http.Request) error {
		inv, found, err := invitationByToken(s.db, r.PathValue("token"))
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Invitation not found")
			return nil
		}

		if inv.SessionStatus == "completed" {
			httpx.Error(w, http.StatusBadRequest, "This session has already passed")
			return nil
		}

		if inv.Status != "confirmed" {
			httpx.Error(w, http.StatusBadRequest, fmt.Sprintf("Cannot cancel — invitation is %s", inv.Status))
			return nil
		}

		invID, sessionID := inv.ID, inv.SessionID
		wasFull, err := s.sessionFull(sessionID)
		if err != nil {
			return err
		}

		params := email.SessionParams{
			To: inv.StudentEmail, StudentName: inv.StudentName, Date: inv.SessionDate,
			StartTime: inv.StartTime, DisciplineName: inv.DisciplineName, ClubName: clubName(s.db), Locale: emailLocale(s.db),
		}
		err = s.inTx(func(t *txn) error {
			if _, err := t.q.Exec("UPDATE invitations SET status = 'cancelled', responded_at = datetime('now') WHERE id = ?", invID); err != nil {
				return err
			}

			t.afterCommit(func(s *Server) {
				log.Printf("invite: invitation %d cancelled by the student: student %d, session %d", invID, inv.StudentID, sessionID)
				s.broadcastSessionInvitation(sessionID, invID, map[string]any{"status": "cancelled"})
				s.broadcastInvitation(inv.Token, "cancelled")
				s.broadcastSessionCounts(sessionID)
				s.notifyInvitation("invitation_cancelled", inv)
				if wasFull {
					s.notifySession("session_no_longer_full", sessionID, inv.SessionDate)
				}

				s.mailer.SendCancellation(params)
			})

			// The decision log records the status the invitation had when it was loaded.
			_, err := t.findAndInviteReplacement(inv.vacated())
			return err
		})
		if err != nil {
			return err
		}

		httpx.OK(w, map[string]any{"success": true, "message": "Your participation has been cancelled."})
		return nil
	})
}

// broadcastInvitation pushes a status change to the student-facing per-token invitation channel.
func (s *Server) broadcastInvitation(token, status string) {
	s.hub.Broadcast(invitationChannel(token), "invitation_updated", map[string]any{"status": status})
}

// invitationExpired reports whether an invitation stored as 'invited' or 'sending' can no
// longer be answered, and if so why. The expiry timer may not have updated the stored status
// yet; a sending invitation only closes when its slot starts.
func (s *Server) invitationExpired(inv invitationDetails) (reason string, expired bool) {
	switch effectiveStatus(inv.timing(), expiryMinutes(s.db), clubLocation(s.db), s.now()) {
	case "invited", "sending":
		return "", false
	case "invalidated":
		return "This time slot has already started", true
	default:
		return "This invitation has expired", true
	}
}

// Invitation status changes live here, whichever route or timer triggers them. They take an
// invitation id and load what they need themselves: each updates the invitation and queues
// the changes to its expiry timer and the student's invitation page, and the emails and
// notifications that go with it. Callers only decide which invitations to change.

// sendInvitation marks the invitation sending and, once committed, emails it to the student.
// Once the mail server has accepted the email the invitation is invited and its expiry period
// starts (see markInvitationEmailSent); if the email can't be sent it becomes email_failed.
// Meanwhile it doesn't expire, as the student has nothing yet, but it can be answered: the
// email may arrive before the server hears it was accepted. Session-wide broadcasts are left
// to the caller, which may send several. It also resends the email of an email_failed
// invitation.
func (t *txn) sendInvitation(invitationID int64) error {
	inv, found, err := invitationByID(t.q, invitationID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("invitation %d not found", invitationID)
	}

	// invited_at is when the student's turn was taken; it is set again once the email has
	// gone out.
	invitedAt := t.now.UTC().Format(time.DateTime) // the format of datetime('now')
	if _, err := t.q.Exec("UPDATE invitations SET status = 'sending', invited_at = ? WHERE id = ?", invitedAt, invitationID); err != nil {
		return err
	}

	params := email.InvitationParams{
		To: inv.StudentEmail, StudentName: inv.StudentName, Date: inv.SessionDate, Token: inv.Token,
		ClubName: clubName(t.q), Locale: emailLocale(t.q),
	}
	t.afterCommit(func(s *Server) {
		if inv.Status == "email_failed" {
			log.Printf("invite: invitation %d email resent: student %d, session %d", invitationID, inv.StudentID, inv.SessionID)
		}

		s.mailer.SendInvitation(params, func(err error) { s.invitationEmailDone(invitationID, err) })
	})

	return nil
}

// invitationEmailDone runs on the mailer's goroutine once an invitation email has been sent
// (sendErr nil) or has failed, and records the outcome. Like a timer callback, it takes s.mu
// itself.
func (s *Server) invitationEmailDone(invitationID int64, sendErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// A panic here would end the process: nothing above the mailer's goroutine recovers it.
	defer func() {
		if p := recover(); p != nil {
			log.Printf("invite: panic recording invitation %d email outcome: %v\n%s", invitationID, p, debug.Stack())
		}
	}()

	mark := (*txn).markInvitationEmailSent
	if sendErr != nil {
		mark = (*txn).markInvitationEmailFailed
	}

	if err := s.inTx(func(t *txn) error { return mark(t, invitationID) }); err != nil {
		log.Printf("invite: record invitation %d email outcome, rolled back: %v", invitationID, err)
	}
}

// markInvitationEmailSent records that the mail server accepted the invitation email: a
// sending invitation becomes invited, and its expiry period starts now. If it was withdrawn while its email waited to be sent,
// withdrawInvitation sent no withdrawal email, as the student hadn't been told about the
// invitation yet; now they have, so it is sent here.
func (t *txn) markInvitationEmailSent(invitationID int64) error {
	inv, found, err := invitationByID(t.q, invitationID)
	if err != nil {
		return err
	}
	if !found {
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d email sent: it no longer exists", invitationID) })
		return nil
	}

	switch inv.Status {
	case "sending":
		invitedAt := t.now.UTC().Format(time.DateTime) // the format of datetime('now')
		if _, err := t.q.Exec("UPDATE invitations SET status = 'invited', invited_at = ? WHERE id = ?", invitedAt, invitationID); err != nil {
			return err
		}

		// A slot that started while the email was being sent has its deadline behind it:
		// the timer fires at once and invalidates the invitation.
		deadline, hasDeadline := invitationDeadline(invitedAt, inv.SessionDate, inv.StartTime, expiryMinutes(t.q), clubLocation(t.q))
		t.afterCommit(func(s *Server) {
			var expiresAt *time.Time
			if hasDeadline {
				s.scheduleInvitationExpiry(invitationID, deadline)
				d := deadline.UTC()
				expiresAt = &d
			}

			s.broadcastSessionInvitation(inv.SessionID, invitationID, map[string]any{"status": "invited", "expires_at": expiresAt})
			s.broadcastSessionCounts(inv.SessionID)
		})
	case "withdrawn":
		params := email.SessionParams{
			To: inv.StudentEmail, StudentName: inv.StudentName, Date: inv.SessionDate,
			StartTime: inv.StartTime, DisciplineName: inv.DisciplineName,
			ClubName: clubName(t.q), Locale: emailLocale(t.q),
		}
		t.afterCommit(func(s *Server) {
			log.Printf("invite: invitation %d email sent after it was withdrawn: sending the withdrawal email", invitationID)
			s.mailer.SendWithdrawal(params)
		})
	default:
		// Answered or expired while the email was being sent.
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d email sent: left %s", invitationID, inv.Status) })
	}

	return nil
}

// markInvitationEmailFailed moves a sending invitation whose email could not be sent to
// email_failed. It keeps its spot, without expiring, since the student never got it, until
// the admin resends the email or withdraws the invitation.
func (t *txn) markInvitationEmailFailed(invitationID int64) error {
	inv, found, err := invitationByID(t.q, invitationID)
	if err != nil {
		return err
	}
	if !found {
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d email failed: it no longer exists", invitationID) })
		return nil
	}

	// Changed while the email was being sent: withdrawn, expired, ...
	if inv.Status != "sending" {
		t.afterCommit(func(*Server) {
			log.Printf("invite: invitation %d email failed: left %s", invitationID, inv.Status)
		})
		return nil
	}

	if _, err := t.q.Exec("UPDATE invitations SET status = 'email_failed' WHERE id = ?", invitationID); err != nil {
		return err
	}

	t.afterCommit(func(s *Server) {
		log.Printf("invite: invitation %d email failed: student %d, session %d", invitationID, inv.StudentID, inv.SessionID)
		s.broadcastSessionInvitation(inv.SessionID, invitationID, map[string]any{"status": "email_failed"})
		s.broadcastSessionCounts(inv.SessionID)
	})

	return nil
}

// withdrawInvitation takes an active invitation out of its session on the admin's behalf. One
// that isn't sent yet (scheduled) only exists in the plan, so it is deleted, and a session
// left without invitations goes back to draft. Any other gets the status withdrawn and, if
// the student knows about it (invited, confirmed), is told. One still sending is told once
// its email has gone out (see markInvitationEmailSent); one whose email failed never is.
// Session-wide broadcasts are left to the caller, which may withdraw several.
func (t *txn) withdrawInvitation(invitationID int64) error {
	inv, found, err := invitationByID(t.q, invitationID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("invitation %d not found", invitationID)
	}

	if inv.Status == "scheduled" {
		if _, err := t.q.Exec("DELETE FROM invitations WHERE id = ?", inv.ID); err != nil {
			return err
		}

		_, err := t.q.Exec("UPDATE training_sessions SET status = 'draft' WHERE id = ? AND status = 'scheduled' AND NOT EXISTS (SELECT 1 FROM invitations WHERE session_id = ?)", inv.SessionID, inv.SessionID)
		return err
	}

	if _, err := t.q.Exec("UPDATE invitations SET status = 'withdrawn', responded_at = datetime('now') WHERE id = ?", inv.ID); err != nil {
		return err
	}

	params := email.SessionParams{
		To: inv.StudentEmail, StudentName: inv.StudentName, Date: inv.SessionDate,
		StartTime: inv.StartTime, DisciplineName: inv.DisciplineName,
		ClubName: clubName(t.q), Locale: emailLocale(t.q),
	}
	t.afterCommit(func(s *Server) {
		s.cancelInvitationExpiry(inv.ID)
		s.broadcastInvitation(inv.Token, "withdrawn")
		if inv.Status == "invited" || inv.Status == "confirmed" {
			s.mailer.SendWithdrawal(params)
		}
	})

	return nil
}

// failUnsentInvitations marks invitations whose email was still waiting to be sent when the
// server last stopped as email_failed: the mailer's queue lives in memory, so they will never
// be sent. Call it on startup, before rehydrateTimers.
func (s *Server) failUnsentInvitations() {
	unsent, err := db.Many[int64](s.db, `
		SELECT inv.id
		FROM invitations inv
		JOIN training_sessions ts ON ts.id = inv.session_id
		WHERE inv.status = 'sending'`)
	if err != nil {
		log.Printf("invite: find unsent invitations: %v", err)
		return
	}

	if len(unsent) > 0 {
		log.Printf("invite: %d invitation email(s) were not sent before the server stopped", len(unsent))
	}

	for _, id := range unsent {
		if err := s.inTx(func(t *txn) error { return t.markInvitationEmailFailed(id) }); err != nil {
			log.Printf("invite: mark invitation %d email failed, rolled back: %v", id, err)
		}
	}
}

// expireInvitation runs when an invitation's expiry timer fires. An invitation whose slot
// has started is invalidated; otherwise it expires and a replacement is invited.
func (t *txn) expireInvitation(invitationID int64) error {
	inv, found, err := invitationByID(t.q, invitationID)
	if err != nil {
		return err
	}
	if !found {
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d not expired: it no longer exists", invitationID) })
		return nil
	}

	// Already handled: confirmed, declined, ...
	if inv.Status != "invited" {
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d not expired: it is %s", invitationID, inv.Status) })
		return nil
	}

	if st := inv.SessionStatus; st == "completed" || st == "cancelled" {
		t.afterCommit(func(*Server) { log.Printf("invite: invitation %d not expired: its session is %s", invitationID, st) })
		return nil
	}

	sessionID := inv.SessionID
	start, ok := slotStart(inv.SessionDate, inv.StartTime, clubLocation(t.q))
	slotStarted := ok && !t.now.Before(start)
	newStatus := "expired"
	if slotStarted {
		newStatus = "invalidated"
	}

	if _, err := t.q.Exec("UPDATE invitations SET status = ?, responded_at = datetime('now') WHERE id = ?", newStatus, invitationID); err != nil {
		return err
	}

	t.afterCommit(func(s *Server) {
		log.Printf("invite: invitation %d %s: student %d, session %d", invitationID, newStatus, inv.StudentID, sessionID)
		s.broadcastSessionInvitation(sessionID, invitationID, map[string]any{"status": newStatus})
		s.broadcastInvitation(inv.Token, newStatus)
		s.broadcastSessionCounts(sessionID)
		s.notifyInvitation("invitation_expired", inv)
	})

	if !slotStarted {
		// inv still carries status 'invited', which the decision log records as the reason.
		_, err := t.findAndInviteReplacement(inv.vacated())
		return err
	}

	return nil
}
