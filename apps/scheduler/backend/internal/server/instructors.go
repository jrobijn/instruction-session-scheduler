package server

import (
	"net/http"

	"github.com/jmoiron/sqlx"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/internal/httpx"
)

type Instructor struct {
	ID        int64  `db:"id" json:"id"`
	FirstName string `db:"first_name" json:"first_name"`
	LastName  string `db:"last_name" json:"last_name"`
	Email     string `db:"email" json:"email"`
	Active    int64  `db:"active" json:"active"`
}

// getInstructor loads a non-deleted instructor.
func getInstructor(q db.Querier, id int64) (Instructor, bool, error) {
	return db.One[Instructor](q, `
		SELECT id, first_name, last_name, email, active FROM instructors
		WHERE id = ? AND deleted_at IS NULL`, id)
}

func (s *Server) instructorRoutes() {
	s.adminRoute("GET /api/instructors", func(w http.ResponseWriter, r *http.Request) error {
		instructors, err := db.Many[Instructor](s.db, `
			SELECT id, first_name, last_name, email, active FROM instructors
			WHERE deleted_at IS NULL
			ORDER BY last_name ASC, first_name ASC`)
		if err != nil {
			return err
		}

		httpx.OK(w, instructors)
		return nil
	})

	s.adminRoute("GET /api/instructors/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		row, found, err := getInstructor(s.db, id)
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		httpx.OK(w, row)
		return nil
	})

	s.adminRoute("POST /api/instructors", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
			Email     string `json:"email"`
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

		row, err := db.Get[Instructor](s.db, "INSERT INTO instructors (first_name, last_name, email) VALUES (?, ?, ?) RETURNING id, first_name, last_name, email, active",
			in.FirstName, in.LastName, in.Email)
		if isUniqueErr(err, "instructors_email") {
			httpx.Error(w, http.StatusConflict, "An instructor with this email already exists")
			return nil
		}
		if err != nil {
			return err
		}

		httpx.JSON(w, http.StatusCreated, row)
		return nil
	})

	s.adminRoute("PUT /api/instructors/{id}", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			FirstName *string `json:"first_name"`
			LastName  *string `json:"last_name"`
			Email     *string `json:"email"`
			Active    *int64  `json:"active"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		var row Instructor
		var found bool
		err = s.db.InTx(func(tx *sqlx.Tx) error {
			res, err := tx.Exec(`
				UPDATE instructors SET
					first_name = COALESCE(?, first_name),
					last_name = COALESCE(?, last_name),
					email = COALESCE(?, email),
					active = COALESCE(?, active)
				WHERE id = ? AND deleted_at IS NULL`,
				in.FirstName, in.LastName, in.Email, in.Active, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}

			row, found, err = getInstructor(tx, id)
			return err
		})
		if isUniqueErr(err, "instructors_email") {
			httpx.Error(w, http.StatusConflict, "An instructor with this email already exists")
			return nil
		}
		if err != nil {
			return err
		}
		if !found {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		httpx.OK(w, row)
		return nil
	})

	s.adminRoute("DELETE /api/instructors/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, ok := pathID(r, "id")
		if !ok {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		if _, found, err := db.One[int](s.db, "SELECT 1 FROM instructors WHERE id = ? AND deleted_at IS NULL", id); err != nil {
			return err
		} else if !found {
			httpx.Error(w, http.StatusNotFound, "Instructor not found")
			return nil
		}

		// Remove the instructor from every session not yet completed.
		type openSlot struct {
			SessionID int64 `db:"session_id"`
			SlotID    int64 `db:"slot_id"`
		}

		slots, err := db.Many[openSlot](s.db, `
			SELECT ss.session_id, ss.id AS slot_id FROM session_slots ss
			JOIN training_sessions ts ON ts.id = ss.session_id
			WHERE ss.instructor_id = ? AND ss.removed = 0 AND ts.status != 'completed'`, id)
		if err != nil {
			return err
		}

		err = s.inTx(func(t *txn) error {
			for _, slot := range slots {
				if _, err := t.removeSlot(slot.SessionID, slot.SlotID); err != nil {
					return err
				}
			}

			// Soft-delete: mark as deleted and deactivate.
			_, err := t.q.Exec("UPDATE instructors SET deleted_at = UTC_TIMESTAMP(), active = 0 WHERE id = ?", id)
			return err
		})
		if err != nil {
			return err
		}

		httpx.Success(w)
		return nil
	})
}
