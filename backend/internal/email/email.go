// Package email renders and sends the student emails.
package email

import (
	"crypto/x509"
	"fmt"
	"html"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Config mirrors the SMTP_* environment variables.
type Config struct {
	Host, Port, User, Pass, From string
	Secure                       bool   // implicit TLS (SMTP_SECURE=true), otherwise STARTTLS when offered
	FrontendURL                  string // base for invitation links
	PreviewDir                   string // EMAIL_PREVIEW_DIR: save HTML of unsent emails here
}

type Mailer struct {
	cfg     Config
	enabled bool

	// sending allows one SMTP connection at a time, so a batch of invitations does not open
	// parallel logins on the club's mail server.
	sending sync.Mutex

	// capture, when set (tests), receives every email instead of it being sent or logged. An
	// error it returns counts as a failed send.
	capture func(to, subject, text, html string) error

	// rootCAs, when set (tests), replaces the system roots for verifying the SMTP server.
	rootCAs *x509.CertPool
}

func New(cfg Config) *Mailer {
	m := &Mailer{cfg: cfg, enabled: cfg.Host != "" && cfg.User != ""}
	if !m.enabled {
		log.Println("email: SMTP not configured, emails are logged to the console instead of sent")
	}

	return m
}

// NewCapturing returns a Mailer that hands every email to capture instead of sending or
// logging it; an error capture returns counts as a failed send. It is meant for tests of
// packages that send email.
func NewCapturing(cfg Config, capture func(to, subject, text, html string) error) *Mailer {
	return &Mailer{cfg: cfg, capture: capture}
}

// deliver sends in the background and logs failures; callers never see SMTP errors, but
// failed, if not nil, is called after a failed send. It always runs on another goroutine, so
// it may take locks the caller holds. send makes the emails go out one after another.
func (m *Mailer) deliver(to, subject, text, htmlBody string, previewLines []string, failed func()) {
	if m.capture != nil {
		if err := m.capture(to, subject, text, htmlBody); err != nil && failed != nil {
			go failed()
		}

		return
	}

	if !m.enabled {
		for _, l := range previewLines {
			log.Printf("email: %s", l)
		}

		if m.cfg.PreviewDir != "" {
			if err := os.MkdirAll(m.cfg.PreviewDir, 0o755); err == nil {
				name := fmt.Sprintf("%d-%s.html", time.Now().UnixMilli(), strings.ToLower(nonAlnum.ReplaceAllString(subject, "-")))
				file := filepath.Join(m.cfg.PreviewDir, name)
				if err := os.WriteFile(file, []byte(htmlBody), 0o644); err == nil {
					log.Printf("email: saved preview %s", file)
				}
			}
		}

		return
	}

	go func() {
		// A panic in this goroutine would end the process; nothing above it recovers.
		defer func() {
			if p := recover(); p != nil {
				log.Printf("email: panic sending to %s (%q): %v\n%s", to, subject, p, debug.Stack())
			}
		}()

		if err := m.send(to, subject, text, htmlBody); err != nil {
			log.Printf("email: send to %s (%q) failed: %v", to, subject, err)
			if failed != nil {
				failed()
			}

			return
		}

		log.Printf("email: sent to %s: %s", to, subject)
	}()
}

var nonAlnum = regexp.MustCompile(`(?i)[^a-z0-9]+`)

// --- Public send functions -------------------------------------------------------------

type InvitationParams struct {
	To, StudentName, Date, Token, ClubName, Locale string
}

// SendInvitation emails the invitation in the background. failed, if not nil, is called on
// another goroutine when the email could not be sent.
func (m *Mailer) SendInvitation(p InvitationParams, failed func()) {
	locale := orEN(p.Locale)
	s := For(locale)
	url := m.frontendURL() + "/invitation/" + p.Token
	subject := f(s.InvitationSubject, p.ClubName)
	date := FormatDate(p.Date, locale)

	body := renderLayout(locale, subject, p.ClubName, strings.Join([]string{
		renderHeading(f(s.Greeting, p.StudentName)),
		renderParagraph(f(s.InvitationBody, html.EscapeString(p.ClubName), html.EscapeString(date))),
		renderParagraph(html.EscapeString(s.InvitationCta)),
		renderButton(url, s.RespondButton, "primary"),
		renderCopyLink(s.CopyLink, url),
		renderSignoff(s.BestRegards, p.ClubName),
	}, ""))
	text := f(s.Greeting, p.StudentName) + "\n\n" + stripHTML(f(s.InvitationBody, p.ClubName, date)) + "\n\n" +
		s.InvitationCta + "\n" + url + "\n\n" + s.BestRegards + "\n" + p.ClubName

	m.deliver(p.To, subject, text, body, []string{
		fmt.Sprintf("📧 [Email Preview] To: %s | Subject: %s", p.To, subject),
		"   Link: " + url,
	}, failed)
}

// SessionParams describe the session in confirmation and cancellation emails.
type SessionParams struct {
	To, StudentName, Date, StartTime, DisciplineName, ClubName, Locale string
}

func (m *Mailer) SendConfirmation(p SessionParams, token string) {
	locale := orEN(p.Locale)
	s := For(locale)
	url := m.frontendURL() + "/invitation/" + token
	subject := f(s.ConfirmationSubject, p.ClubName)
	date := FormatDate(p.Date, locale)

	body := renderLayout(locale, subject, p.ClubName, strings.Join([]string{
		renderHeading(f(s.Greeting, p.StudentName)),
		renderParagraph(f(s.ConfirmationBody, html.EscapeString(p.ClubName))),
		renderDetails(sessionRows(s, date, p.StartTime, p.DisciplineName), "success"),
		renderParagraph(html.EscapeString(s.CancelExplanation)),
		renderButton(url, s.CancelButton, "secondary"),
		renderCopyLink(s.CopyLink, url),
		renderSignoff(s.SeeYou, p.ClubName),
	}, ""))
	text := f(s.Greeting, p.StudentName) + "\n\n" + stripHTML(f(s.ConfirmationBody, p.ClubName)) + "\n\n" +
		sessionText(s, date, p.StartTime, p.DisciplineName) + "\n" + s.CancelExplanation + "\n" + url + "\n\n" + s.SeeYou + "\n" + p.ClubName

	m.deliver(p.To, subject, text, body, []string{
		fmt.Sprintf("📧 [Confirmation Email Preview] To: %s | Subject: %s", p.To, subject),
		"   Cancel link: " + url,
	}, nil)
}

func (m *Mailer) SendCancellation(p SessionParams) {
	locale := orEN(p.Locale)
	s := For(locale)
	m.sendCancellationLike(p, f(s.CancellationSubject, p.ClubName), f(s.CancellationBody, html.EscapeString(p.ClubName)),
		stripHTML(f(s.CancellationBody, p.ClubName)), "📧 [Cancellation Email Preview]")
}

func (m *Mailer) SendAdminCancellation(p SessionParams) {
	locale := orEN(p.Locale)
	s := For(locale)
	m.sendCancellationLike(p, f(s.AdminCancellationSubject, p.ClubName), f(s.AdminCancellationBody, html.EscapeString(p.ClubName)),
		stripHTML(f(s.AdminCancellationBody, p.ClubName)), "📧 [Admin Cancellation Email Preview]")
}

func (m *Mailer) sendCancellationLike(p SessionParams, subject, bodyHTML, bodyText, previewLabel string) {
	locale := orEN(p.Locale)
	s := For(locale)
	date := FormatDate(p.Date, locale)
	body := renderLayout(locale, subject, p.ClubName, strings.Join([]string{
		renderHeading(f(s.Greeting, p.StudentName)),
		renderParagraph(bodyHTML),
		renderDetails(sessionRows(s, date, p.StartTime, p.DisciplineName), "danger"),
		renderSignoff(s.BestRegards, p.ClubName),
	}, ""))
	text := f(s.Greeting, p.StudentName) + "\n\n" + bodyText + "\n\n" +
		sessionText(s, date, p.StartTime, p.DisciplineName) + "\n" + s.BestRegards + "\n" + p.ClubName
	m.deliver(p.To, subject, text, body, []string{fmt.Sprintf("%s To: %s | Subject: %s", previewLabel, p.To, subject)}, nil)
}

func (m *Mailer) frontendURL() string {
	if m.cfg.FrontendURL != "" {
		return m.cfg.FrontendURL
	}

	return "http://localhost:5173"
}

func orEN(locale string) string {
	if locale == "" {
		return "en"
	}

	return locale
}

func sessionText(s Strings, date, startTime, discipline string) string {
	t := s.DateLabel + " " + date + "\n" + s.TimeLabel + " " + startTime + "\n"
	if discipline != "" {
		t += s.DisciplineLabel + " " + discipline + "\n"
	}

	return t
}

// FormatDate renders a YYYY-MM-DD date in long form, e.g. "Friday, 16 October 2026" (en)
// or "vrijdag 16 oktober 2026" (nl). A date that does not parse is returned unchanged.
func FormatDate(date, locale string) string {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return date
	}

	if locale == "nl" {
		return fmt.Sprintf("%s %d %s %d", nlWeekdays[d.Weekday()], d.Day(), nlMonths[d.Month()-1], d.Year())
	}

	return fmt.Sprintf("%s, %d %s %d", enWeekdays[d.Weekday()], d.Day(), enMonths[d.Month()-1], d.Year())
}

var tags = regexp.MustCompile(`<[^>]*>`)

func stripHTML(s string) string { return tags.ReplaceAllString(s, "") }
