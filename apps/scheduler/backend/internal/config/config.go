// Package config loads settings from the environment, optionally seeded from a .env file.
package config

import (
	"bufio"
	"errors"
	"os"
	"strings"
)

type Config struct {
	Port          string
	FrontendURL   string
	AdminPassword string
	JWTSecret     string
	DBDSN         string // e.g. user:pass@tcp(host:3306)/scheduler
	PublicDir     string
	Production    bool

	SMTPHost   string
	SMTPPort   string
	SMTPSecure bool
	SMTPUser   string
	SMTPPass   string
	SMTPFrom   string

	// EmailPreviewDir: when SMTP is not configured, unsent emails are saved here as HTML.
	EmailPreviewDir string
}

// DevDBDSN is the database of the docker-compose.dev.yml at the repository root.
const DevDBDSN = "scheduler:scheduler@tcp(127.0.0.1:3306)/scheduler"

// Load reads .env (if present) without overriding variables already set, then builds a Config.
// It fails if ADMIN_PASSWORD is unset, since nobody could log in, and in production if DB_DSN
// is unset, rather than fall back to the development database.
func Load() (Config, error) {
	loadDotEnv(".env")

	adminPassword := os.Getenv("ADMIN_PASSWORD")
	if adminPassword == "" {
		return Config{}, errors.New("ADMIN_PASSWORD is not set")
	}

	production := os.Getenv("APP_ENV") == "production"
	if production && os.Getenv("DB_DSN") == "" {
		return Config{}, errors.New("DB_DSN is not set")
	}

	return Config{
		Port:          firstNonEmpty(os.Getenv("PORT"), "3001"),
		FrontendURL:   firstNonEmpty(os.Getenv("FRONTEND_URL"), "http://localhost:5173"),
		AdminPassword: adminPassword,
		JWTSecret:     firstNonEmpty(os.Getenv("JWT_SECRET"), adminPassword),
		DBDSN:         firstNonEmpty(os.Getenv("DB_DSN"), DevDBDSN),
		PublicDir:     firstNonEmpty(os.Getenv("PUBLIC_DIR"), "public"),
		Production:    production,

		SMTPHost:   os.Getenv("SMTP_HOST"),
		SMTPPort:   firstNonEmpty(os.Getenv("SMTP_PORT"), "587"),
		SMTPSecure: os.Getenv("SMTP_SECURE") == "true",
		SMTPUser:   os.Getenv("SMTP_USER"),
		SMTPPass:   os.Getenv("SMTP_PASS"),
		SMTPFrom:   os.Getenv("SMTP_FROM"),

		EmailPreviewDir: os.Getenv("EMAIL_PREVIEW_DIR"),
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

// loadDotEnv supports the subset of dotenv syntax used by .env.example:
// KEY=value lines, # comments, optional surrounding quotes.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		} else if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}

		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, value)
		}
	}
}
