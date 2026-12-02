package config

import (
	"strings"
	"testing"
	"time"
)

func validConfigForURLTest() *Config {
	return &Config{
		Server: ServerConfig{
			Env:          "development",
			Port:         8080,
			ReadTimeout:  10 * time.Second,
			WriteTimeout: 10 * time.Second,
		},
		Database: DatabaseConfig{
			MaxOpenConns: 10,
		},
		Redis: RedisConfig{Host: "localhost", Port: 6379},
		NATS:  NATSConfig{URL: "nats://localhost:4222", Stream: "vigilagent"},
		Auth: AuthConfig{
			JWTSecret:     strings.Repeat("a", 32),
			JWTExpiration: time.Hour,
		},
		LLM: LLMConfig{DefaultModel: "test-model"},
		Log: LogConfig{Level: "info", Format: "json"},
	}
}

func TestDatabaseDSN_URLPrecedence(t *testing.T) {
	const uri = "postgresql://postgres:secret@db.example.supabase.co:5432/postgres?sslmode=require"
	db := DatabaseConfig{
		URL:      uri,
		Host:     "ignored",
		Port:     1,
		User:     "ignored",
		Password: "ignored",
		Name:     "ignored",
		SSLMode:  "disable",
	}
	if got := db.DSN(); got != uri {
		t.Fatalf("DSN() = %q, want the URL verbatim %q", got, uri)
	}
}

func TestDatabaseDSN_FallsBackToFields(t *testing.T) {
	db := DatabaseConfig{Host: "localhost", Port: 5432, User: "u", Password: "p", Name: "n", SSLMode: "disable"}
	got := db.DSN()
	if !strings.Contains(got, "host=localhost") || !strings.Contains(got, "dbname=n") {
		t.Fatalf("DSN() = %q, want host/dbname fields", got)
	}
}

func TestValidate_AcceptsDatabaseURL(t *testing.T) {
	cfg := validConfigForURLTest()
	cfg.Database.URL = "postgresql://postgres:secret@db.example.supabase.co:5432/postgres?sslmode=require"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid database URL rejected: %v", err)
	}
}

func TestValidate_RejectsBadDatabaseURL(t *testing.T) {
	cases := map[string]string{
		"bad scheme":     "mysql://u:p@h:3306/db",
		"missing host":   "postgresql:///db",
		"missing dbname": "postgresql://u:p@h:5432/",
		"not a uri":      "://not-a-uri",
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfigForURLTest()
			cfg.Database.URL = uri
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected error for %q, got nil", uri)
			}
		})
	}
}

func TestValidate_ProductionRejectsSSLModeDisableInURL(t *testing.T) {
	cfg := validConfigForURLTest()
	cfg.Server.Env = "production"
	cfg.Database.URL = "postgresql://postgres:real-password@db.example.supabase.co:5432/postgres?sslmode=disable"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "sslmode") {
		t.Fatalf("expected sslmode error, got %v", err)
	}
}
