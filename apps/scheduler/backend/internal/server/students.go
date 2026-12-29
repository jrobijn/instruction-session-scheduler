package server

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/internal/httpx"
)

type Student struct {
	ID            int64   `db:"id" json:"id"`
	FirstName     string  `db:"first_name" json:"first_name"`
	LastName      string  `db:"last_name" json:"last_name"`
	Email         string  `db:"email" json:"email"`
	MembershipID  string  `db:"membership_id" json:"membership_id"`
	PreferredDays string  `db:"preferred_days" json:"preferred_days"` // weekday numbers joined by |, 0 = Sunday
	Active        int64   `db:"active" json:"active"`
	CooldownUntil *string `db:"cooldown_until" json:"cooldown_until"`
}

// getStudent loads a non-deleted student.
func getStudent(q db.Querier, id int64) (Student, bool, error) {
	return db.One[Student](q, `
		SELECT id, first_name, last_name, email, membership_id, preferred_days, active, cooldown_until
		FROM students
		WHERE id = ? AND deleted_at IS NULL`, id)
}

// everyDay is the default preferred_days: every weekday.
const everyDay = "0|1|2|3|4|5|6"

// StudentListItem is a student in the students list. Attendance counts confirmed invitations
// to completed sessions.
type StudentListItem struct {
	Student
	Group            *StudentGroup `json:"group"`
	BuddyGroup       *GroupRef     `json:"buddy_group"`
	AttendedSessions int64         `json:"attended_sessions"`
	NoShowCount      int64         `json:"no_show_count"`
}

type StudentGroup struct {
	ID    int64  `db:"id" json:"id"`
	Name  string `db:"name" json:"name"`
	Color string `db:"color" json:"color"`
}

// StudentRef identifies a student in search results.
type StudentRef struct {
	ID        int64  `db:"id" json:"id"`
	FirstName string `db:"first_name" json:"first_name"`
	LastName  string `db:"last_name" json:"last_name"`
	Email     string `db:"email" json:"email"`
}

func (s *Server) studentRoutes() {
	s.adminRoute("GET /api/students", func(w http.ResponseWriter, r *http.Request) error {
		students, err := db.Many[Student](s.db, `
			SELECT id, first_name, last_name, email, membership_id, preferred_days, active, cooldown_until
			FROM students
			WHERE deleted_at IS NULL
			ORDER BY last_name ASC, first_name ASC`)
		if err != nil {
			return err
		}

		type membership struct {
			StudentID int64 `db:"student_id"`
			StudentGroup
		}

		memberships, err := db.Many[membership](s.db, `
			SELECT sg.student_id, g.id, g.name, g.color
			FROM student_groups sg
			JOIN groups g ON g.id = sg.group_id`)
		if err != nil {
			return err
		}

		groupByStudent := map[int64]StudentGroup{}
		for _, m := range memberships {
			groupByStudent[m.StudentID] = m.StudentGroup
		}

		type buddyMembership struct {
			StudentID    int64 `db:"student_id"`
			BuddyGroupID int64 `db:"buddy_group_id"`
		}

		buddyMemberships, err := db.Many[buddyMembership](s.db, "SELECT student_id, buddy_group_id FROM buddy_group_members ORDER BY id")
		if err != nil {
			return err
		}

		type attendance struct {
			StudentID int64 `db:"student_id"`
			Attended  int64 `db:"attended"`
			NoShows   int64 `db:"no_shows"`
		}

		attendances, err := db.Many[attendance](s.db, `
			SELECT inv.student_id, SUM(inv.no_show = 0) AS attended, SUM(inv.no_show != 0) AS no_shows
			FROM invitations inv
			JOIN training_sessions ts ON ts.id = inv.session_id
			WHERE inv.status = 'confirmed' AND ts.status = 'completed'
			GROUP BY inv.student_id`)
		if err != nil {
			return err
		}

		attendanceByStudent := make(map[int64]attendance, len(attendances))
		for _, a := range attendances {
			attendanceByStudent[a.StudentID] = a
		}

		firstNameByID := make(map[int64]string, len(students))
		for _, st := range students {
			firstNameByID[st.ID] = st.FirstName
		}

		// Buddy group names are the listed (non-deleted) members' first names.
		namesByBuddyGroup := map[int64][]string{}
		for _, m := range buddyMemberships {
			if name, ok := firstNameByID[m.StudentID]; ok {
				namesByBuddyGroup[m.BuddyGroupID] = append(namesByBuddyGroup[m.BuddyGroupID], name)
			}
		}

		buddyByStudent := map[int64]GroupRef{}
		for _, m := range buddyMemberships {
			buddyByStudent[m.StudentID] = GroupRef{ID: m.BuddyGroupID, Name: strings.Join(namesByBuddyGroup[m.BuddyGroupID], " & ")}
		}

		out := make([]StudentListItem, len(students))
		for i, st := range students {
			out[i].Student = st
			if g, ok := groupByStudent[st.ID]; ok {
				out[i].Group = &g
			}

			if bg, ok := buddyByStudent[st.ID]; ok {
				out[i].BuddyGroup = &bg
			}

			a := attendanceByStudent[st.ID]
			out[i].AttendedSessions = a.Attended
			out[i].NoShowCount = a.NoShows
		}

		httpx.OK(w, out)
		return nil
	})

	s.adminRoute("GET /api/students/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		row, found, err := getStudent(s.db, id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		httpx.OK(w, row)
		return nil
	})

	s.adminRoute("GET /api/students/{id}/invitations", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		type invitation struct {
			ID          int64            `db:"id" json:"id"`
			Status      InvitationStatus `db:"status" json:"status"`
			SessionDate string           `db:"session_date" json:"session_date"`
			StartTime   string           `db:"start_time" json:"start_time"`
		}

		invitations, err := db.Many[invitation](s.db, `
			SELECT i.id, i.status, ts.date AS session_date, tsl.start_time
			FROM invitations i
			JOIN training_sessions ts ON ts.id = i.session_id
			JOIN timeslots tsl ON tsl.id = i.timeslot_id
			WHERE i.student_id = ? AND i.status IN ('scheduled', 'sending', 'invited', 'email_failed', 'confirmed')
				AND ts.status != 'completed'
			ORDER BY ts.date ASC, tsl.start_time ASC`, id)
		if err != nil {
			return err
		}

		httpx.OK(w, invitations)
		return nil
	})

	s.adminRoute("GET /api/students/{id}/invitation-history", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		type historyEntry struct {
			ID             int64            `db:"id" json:"id"`
			Status         InvitationStatus `db:"status" json:"status"`
			InvitedAt      string           `db:"invited_at" json:"invited_at"`
			RespondedAt    *string          `db:"responded_at" json:"responded_at"`
			SessionDate    string           `db:"session_date" json:"session_date"`
			StartTime      string           `db:"start_time" json:"start_time"`
			DisciplineName *string          `db:"discipline_name" json:"discipline_name"`
			GroupName      *string          `db:"group_name" json:"group_name"`
			GroupColor     *string          `db:"group_color" json:"group_color"`
		}

		invitations, err := db.Many[historyEntry](s.db, `
			SELECT i.id, i.status, i.invited_at, i.responded_at,
				ts.date AS session_date, tsl.start_time,
				d.name AS discipline_name,
				g.name AS group_name, g.color AS group_color
			FROM invitations i
			JOIN training_sessions ts ON ts.id = i.session_id
			JOIN timeslots tsl ON tsl.id = i.timeslot_id
			LEFT JOIN disciplines d ON d.id = i.discipline_id
			LEFT JOIN groups g ON g.id = i.group_id
			WHERE i.student_id = ?
			ORDER BY i.invited_at DESC, ts.date DESC, tsl.start_time DESC`, id)
		if err != nil {
			return err
		}

		httpx.OK(w, invitations)
		return nil
	})

	s.adminRoute("POST /api/students", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			FirstName     string `json:"first_name"`
			LastName      string `json:"last_name"`
			Email         string `json:"email"`
			MembershipID  string `json:"membership_id"`
			PreferredDays string `json:"preferred_days"` // "" for the column default (every day)
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		if in.FirstName == "" || in.LastName == "" || in.Email == "" {
			httpx.Error(w, http.StatusBadRequest, "First name, last name and email are required")
			return nil
		}

		if in.PreferredDays == "" {
			in.PreferredDays = everyDay
		}

		row, err := db.Get[Student](s.db, `
			INSERT INTO students (first_name, last_name, email, membership_id, preferred_days)
			VALUES (?, ?, ?, ?, ?)
			RETURNING id, first_name, last_name, email, membership_id, preferred_days, active, cooldown_until`,
			in.FirstName, in.LastName, in.Email, in.MembershipID, in.PreferredDays)
		if isUniqueErr(err, "students_email") {
			httpx.Error(w, http.StatusConflict, "A student with this email already exists")
			return nil
		}
		if err != nil {
			return err
		}

		// Auto-add to the default group.
		if defaultGroup, found, err := db.One[int64](s.db, "SELECT id FROM groups WHERE is_default = 1"); err != nil {
			return err
		} else if found {
			if _, err := s.db.Exec("INSERT INTO student_groups (student_id, group_id, joined_at) VALUES (?, ?, UTC_TIMESTAMP()) ON DUPLICATE KEY UPDATE student_id = student_id", row.ID, defaultGroup); err != nil {
				return err
			}
		}

		httpx.JSON(w, http.StatusCreated, row)
		return nil
	})

	s.adminRoute("PUT /api/students/{id}", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			FirstName     *string `json:"first_name"`
			LastName      *string `json:"last_name"`
			Email         *string `json:"email"`
			MembershipID  *string `json:"membership_id"`
			Active        *int64  `json:"active"`
			PreferredDays *string `json:"preferred_days"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		student, found, err := getStudent(s.db, id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		var row Student
		err = s.db.InTx(func(tx *sqlx.Tx) error {
			if _, err := tx.Exec(`
				UPDATE students SET
					first_name = COALESCE(?, first_name),
					last_name = COALESCE(?, last_name),
					email = COALESCE(?, email),
					membership_id = COALESCE(?, membership_id),
					active = COALESCE(?, active),
					preferred_days = COALESCE(?, preferred_days)
				WHERE id = ?`,
				in.FirstName, in.LastName, in.Email, in.MembershipID,
				in.Active, in.PreferredDays, id); err != nil {
				return err
			}

			// Reactivation (active: 1 over a stored 0) moves the queue position.
			if in.Active != nil && *in.Active == 1 && student.Active == 0 {
				if _, err := tx.Exec("UPDATE student_groups SET reactivated_at = UTC_TIMESTAMP() WHERE student_id = ?", id); err != nil {
					return err
				}
			}

			var err error
			row, _, err = getStudent(tx, id)
			return err
		})
		if isUniqueErr(err, "students_email") {
			httpx.Error(w, http.StatusConflict, "A student with this email already exists")
			return nil
		}
		if err != nil {
			return err
		}

		httpx.OK(w, row)
		return nil
	})

	s.adminRoute("DELETE /api/students/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		// Withdraw open invitations to sessions not yet completed.
		open, err := db.Many[struct {
			ID        int64 `db:"id"`
			SessionID int64 `db:"session_id"`
		}](s.db, `
			SELECT inv.id, inv.session_id
			FROM invitations inv
			JOIN training_sessions ts ON ts.id = inv.session_id
			WHERE inv.student_id = ? AND inv.status IN ('scheduled', 'sending', 'invited', 'email_failed', 'confirmed') AND ts.status != 'completed'`, id)
		if err != nil {
			return err
		}

		var sessions []int64
		err = s.inTx(func(t *txn) error {
			for _, inv := range open {
				if err := t.withdrawInvitation(inv.ID); err != nil {
					return err
				}

				if sid := inv.SessionID; !slices.Contains(sessions, sid) {
					sessions = append(sessions, sid)
				}
			}

			// Soft-delete: mark as deleted and deactivate.
			_, err := t.q.Exec("UPDATE students SET deleted_at = UTC_TIMESTAMP(), active = 0 WHERE id = ?", id)
			return err
		})
		if err != nil {
			return err
		}

		for _, sid := range sessions {
			s.broadcastSessionReload(sid)
			s.broadcastSessionCounts(sid)
		}

		httpx.Success(w)
		return nil
	})

	s.adminRoute("GET /api/students/{id}/preferred-timeslots", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		type preference struct {
			TimetableID int64 `db:"timetable_id"`
			TimeslotID  int64 `db:"timeslot_id"`
		}

		preferences, err := db.Many[preference](s.db, "SELECT timetable_id, timeslot_id FROM student_preferred_timeslots WHERE student_id = ?", id)
		if err != nil {
			return err
		}

		// Timeslot ids by timetable id; timetables without preferences are absent (= all timeslots).
		byTimetable := map[int64][]int64{}
		for _, p := range preferences {
			byTimetable[p.TimetableID] = append(byTimetable[p.TimetableID], p.TimeslotID)
		}

		httpx.OK(w, byTimetable)
		return nil
	})

	s.adminRoute("PUT /api/students/{id}/preferred-timeslots/{timetableId}", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			TimeslotIDs []int64 `json:"timeslot_ids"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		if in.TimeslotIDs == nil {
			httpx.Error(w, http.StatusBadRequest, "timeslot_ids array is required")
			return nil
		}

		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		timetableID, ok := pathID(r, "timetableId")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Timetable not found")
			return nil
		}

		if _, found, err := db.One[int](s.db, "SELECT 1 FROM timetables WHERE id = ?", timetableID); err != nil {
			return err
		} else if !found {
			httpx.Error(w, http.StatusNotFound, "Timetable not found")
			return nil
		}

		all, err := db.Many[int64](s.db, "SELECT id FROM timeslots WHERE timetable_id = ?", timetableID)
		if err != nil {
			return err
		}

		// Keep only ids of this timetable's timeslots, once each, in the order sent.
		var selected []int64
		seen := map[int64]bool{}
		for _, tsID := range in.TimeslotIDs {
			if slices.Contains(all, tsID) && !seen[tsID] {
				seen[tsID] = true
				selected = append(selected, tsID)
			}
		}

		err = s.db.InTx(func(tx *sqlx.Tx) error {
			if _, err := tx.Exec("DELETE FROM student_preferred_timeslots WHERE student_id = ? AND timetable_id = ?", id, timetableID); err != nil {
				return err
			}

			// Selecting every timeslot is stored as no preference (= all).
			if len(selected) == len(all) {
				return nil
			}

			for _, tsID := range selected {
				if _, err := tx.Exec("INSERT INTO student_preferred_timeslots (student_id, timeslot_id, timetable_id) VALUES (?, ?, ?)", id, tsID, timetableID); err != nil {
					return err
				}
			}

			return nil
		})
		if err != nil {
			return err
		}

		httpx.Success(w)
		return nil
	})

	s.adminRoute("GET /api/students/{id}/groups", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		type studentGroup struct {
			ID        int64  `db:"id" json:"id"`
			Name      string `db:"name" json:"name"`
			IsDefault int64  `db:"is_default" json:"is_default"`
		}

		g, found, err := db.One[studentGroup](s.db, `
			SELECT g.id, g.name, g.is_default FROM groups g
			JOIN student_groups sg ON sg.group_id = g.id
			WHERE sg.student_id = ?`, id)
		if err != nil {
			return err
		}
		if !found {
			httpx.OK(w, nil) // null when the student has no group
			return nil
		}

		httpx.OK(w, g)
		return nil
	})

	s.adminRoute("PUT /api/students/{id}/groups", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			GroupID int64 `json:"group_id"` // 0 or null: no group
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		_, found, err := db.One[int](s.db, "SELECT 1 FROM students WHERE id = ? AND deleted_at IS NULL", id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		err = s.db.InTx(func(tx *sqlx.Tx) error {
			if _, err := tx.Exec("DELETE FROM student_groups WHERE student_id = ?", id); err != nil {
				return err
			}

			if in.GroupID != 0 {
				_, err := tx.Exec("INSERT INTO student_groups (student_id, group_id, joined_at) VALUES (?, ?, UTC_TIMESTAMP())", id, in.GroupID)
				return err
			}

			return nil
		})
		if err != nil {
			return err
		}

		httpx.Success(w)
		return nil
	})

	s.adminRoute("PUT /api/students/{id}/cooldown", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			Days float64 `json:"days"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		days := in.Days
		if days <= 0 {
			httpx.Error(w, http.StatusBadRequest, "A positive number of days is required")
			return nil
		}

		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		// new Date(Date.now() + days * 864e5).toISOString() truncated to whole seconds, UTC.
		ms := math.Trunc(float64(time.Now().UnixMilli()) + days*24*60*60*1000)
		cooldownUntil := time.UnixMilli(int64(ms)).UTC().Format(time.DateTime)
		var row Student
		var found bool
		err = s.db.InTx(func(tx *sqlx.Tx) error {
			res, err := tx.Exec("UPDATE students SET cooldown_until = ? WHERE id = ? AND deleted_at IS NULL", cooldownUntil, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}

			row, found, err = getStudent(tx, id)
			return err
		})
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		httpx.OK(w, row)
		return nil
	})

	s.adminRoute("DELETE /api/students/{id}/cooldown", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		// End the cooldown now rather than erasing it, so its end still counts for the queue position.
		var row Student
		var found bool
		err := s.db.InTx(func(tx *sqlx.Tx) error {
			res, err := tx.Exec(`
				UPDATE students
				SET cooldown_until = CASE WHEN cooldown_until > UTC_TIMESTAMP() THEN UTC_TIMESTAMP() ELSE cooldown_until END
				WHERE id = ? AND deleted_at IS NULL`, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}

			row, found, err = getStudent(tx, id)
			return err
		})
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		httpx.OK(w, row)
		return nil
	})

	// "Invite next": the student jumps their group's queue until they get a counted invitation.
	s.adminRoute("PUT /api/students/{id}/invite-next", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		type request struct {
			Enabled *bool `json:"enabled"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		if in.Enabled == nil {
			httpx.Error(w, http.StatusBadRequest, "enabled (boolean) is required")
			return nil
		}

		res, err := s.db.Exec(`
			UPDATE students SET invite_next_at = CASE WHEN ? THEN UTC_TIMESTAMP() END
			WHERE id = ? AND deleted_at IS NULL`, *in.Enabled, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			httpx.Error(w, http.StatusNotFound, "Student not found")
			return nil
		}

		httpx.Success(w)
		return nil
	})
}
