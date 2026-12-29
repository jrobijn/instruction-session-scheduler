package server

import (
	"net/http"
	"strconv"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/internal/httpx"
)

func clubName(q db.Querier) string    { return db.Setting(q, "club_name", "Sports Club") }
func emailLocale(q db.Querier) string { return db.Setting(q, "email_locale", "en") }
func clubDays(q db.Querier) string    { return db.Setting(q, "club_days", "0|1|2|3|4|5|6") }

func (s *Server) settingsRoutes() {
	s.adminRoute("GET /api/settings", func(w http.ResponseWriter, r *http.Request) error {
		type setting struct {
			Name  string `db:"name"`
			Value string `db:"value"`
		}

		entries, err := db.Many[setting](s.db, "SELECT name, value FROM settings")
		if err != nil {
			return err
		}

		settings := make(map[string]string, len(entries))
		for _, st := range entries {
			settings[st.Name] = st.Value
		}

		httpx.OK(w, settings)
		return nil
	})

	s.adminRoute("PUT /api/settings/{key}", func(w http.ResponseWriter, r *http.Request) error {
		type request struct {
			Value *string `json:"value"`
		}

		in, err := decode[request](r)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return nil
		}

		if in.Value == nil {
			httpx.Error(w, http.StatusBadRequest, "Value is required")
			return nil
		}

		key, value := r.PathValue("key"), *in.Value
		switch key {
		case "timezone":
			if _, err := time.LoadLocation(value); err != nil {
				httpx.Error(w, http.StatusBadRequest, "Invalid time zone")
				return nil
			}
		case "slot_number_digits":
			if n, err := strconv.Atoi(value); err != nil || n < 1 || n > 6 {
				httpx.Error(w, http.StatusBadRequest, "Slot number digits must be a whole number from 1 to 6")
				return nil
			}
		}

		if _, err := s.db.Exec("INSERT INTO settings (name, value) VALUES (?, ?) ON DUPLICATE KEY UPDATE value = VALUES(value)", key, value); err != nil {
			return err
		}

		if (key == "invitation_expiry_minutes" || key == "timezone") && s.onExpirySettingsChanged != nil {
			s.onExpirySettingsChanged()
		}

		httpx.OK(w, map[string]string{"key": key, "value": value})
		return nil
	})
}
