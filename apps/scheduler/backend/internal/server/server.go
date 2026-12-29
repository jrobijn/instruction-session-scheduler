// Package server wires the HTTP routes.
package server

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/auth"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/config"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/db"
	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/email"
	"github.com/jrobijn/instruction-session-scheduler/internal/httpx"
	"github.com/jrobijn/instruction-session-scheduler/internal/sse"
)

type Server struct {
	cfg    config.Config
	db     *db.DB
	hub    *sse.Hub
	mailer *email.Mailer
	mux    *http.ServeMux

	now func() time.Time // tests pin it with pinClock

	// mu serializes request handlers (except SSE streams) and timer callbacks, making each
	// read-modify-write sequence atomic without transactions. It also guards timers.
	mu     sync.Mutex
	timers map[int64]*time.Timer // expiry timer per invited invitation

	onExpirySettingsChanged func() // reschedules expiry timers
}

func New(cfg config.Config, database *db.DB, hub *sse.Hub, mailer *email.Mailer) *Server {
	s := &Server{
		cfg: cfg, db: database, hub: hub, mailer: mailer,
		mux:    http.NewServeMux(),
		now:    time.Now,
		timers: map[int64]*time.Timer{},
	}
	s.onExpirySettingsChanged = s.rehydrateTimers
	s.routes()
	return s
}

// Start marks invitations whose email the last run didn't send as email_failed and schedules
// expiry timers for pending invitations; call once before serving.
func (s *Server) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failUnsentInvitations()
	s.rehydrateTimers()
}

// Stop cancels all expiry timers.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.clearAllTimers()
}

func (s *Server) Handler() http.Handler {
	return accessLog(s.mux)
}

func (s *Server) routes() {
	m := s.mux

	s.authRoutes()
	s.eventRoutes()
	s.settingsRoutes()
	s.notificationRoutes()
	s.buddyGroupRoutes()
	s.instructorRoutes()
	s.disciplineRoutes()
	s.timetableRoutes()
	s.queueRoutes()
	s.groupRoutes()
	s.studentRoutes()
	s.sessionRoutes()
	s.invitationRoutes()

	m.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		httpx.OK(w, map[string]string{"status": "ok"})
	})

	// Serve the built frontend, falling back to index.html for client-side routes.
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}

		clean := filepath.Clean("/" + r.URL.Path)
		candidate := filepath.Join(s.cfg.PublicDir, filepath.FromSlash(clean))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && !strings.Contains(clean, "/.") {
			http.ServeFile(w, r, candidate)
			return
		}

		index := filepath.Join(s.cfg.PublicDir, "index.html")
		if _, err := os.Stat(index); err != nil {
			http.NotFound(w, r)
			return
		}

		http.ServeFile(w, r, index)
	})
}

// admin wraps a handler, rejecting requests without a valid admin auth cookie.
func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(authCookie)
		if err != nil || c.Value == "" {
			httpx.Error(w, http.StatusUnauthorized, "Authentication required")
			return
		}

		if _, err := auth.Verify(s.cfg.JWTSecret, c.Value); err != nil {
			httpx.Error(w, http.StatusUnauthorized, "Invalid or expired token")
			return
		}

		next(w, r)
	}
}

// handlerFunc is an http.HandlerFunc that may return an error, which becomes a 500. Handlers
// write client errors themselves (httpx.Error, then return nil) and write nothing before
// returning an error.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

func (s *Server) wrap(fn handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()

		if err := fn(w, r); err != nil {
			s.internalError(w, err)
		}
	}
}

// adminRoute registers an authenticated route.
func (s *Server) adminRoute(pattern string, fn handlerFunc) {
	s.mux.HandleFunc(pattern, s.admin(s.wrap(fn)))
}

// publicRoute registers an unauthenticated route.
func (s *Server) publicRoute(pattern string, fn handlerFunc) {
	s.mux.HandleFunc(pattern, s.wrap(fn))
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	log.Printf("server: internal error: %v", err)
	httpx.Error(w, http.StatusInternalServerError, "Internal server error")
}
