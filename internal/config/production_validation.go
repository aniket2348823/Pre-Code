package config

import (
	"fmt"
	"os"
	"strings"
)

// ValidateProduction checks for insecure defaults that must not be used in production.
func ValidateProduction(cfg *Config) error {
	if cfg.Server.Env != "production" {
		return nil
	}

	var errs []string

	// Reject default JWT secret in production
	if cfg.Auth.JWTSecret == "" {
		errs = append(errs, "VIGILAGENT_JWT_SECRET must be set in production")
	}
	if cfg.Auth.JWTSecret == "change-me-in-production" || cfg.Auth.JWTSecret == "secret" || cfg.Auth.JWTSecret == "default" {
		errs = append(errs, "VIGILAGENT_JWT_SECRET must not be a default/insecure value in production")
	}
	if len(cfg.Auth.JWTSecret) < 32 {
		errs = append(errs, "VIGILAGENT_JWT_SECRET must be at least 32 characters in production")
	}

	// Check for placeholder API keys
	placeholders := []struct{ key, name string }{
		{cfg.LLM.OpenAIKey, "VIGILAGENT_OPENAI_API_KEY"},
		{cfg.LLM.AnthropicKey, "VIGILAGENT_ANTHROPIC_API_KEY"},
	}
	for _, p := range placeholders {
		if p.key != "" && (strings.Contains(strings.ToLower(p.key), "placeholder") || strings.Contains(strings.ToLower(p.key), "sk-xxx")) {
			errs = append(errs, fmt.Sprintf("%s appears to be a placeholder value", p.name))
		}
	}

	// Check database Host
	if cfg.Database.Host == "" || cfg.Database.Host == "localhost" || cfg.Database.Host == "127.0.0.1" {
		errs = append(errs, "VIGILAGENT_DATABASE_HOST must be set to a real database in production")
	}

	// Check Redis Host
	if cfg.Redis.Host == "" || cfg.Redis.Host == "localhost" || cfg.Redis.Host == "127.0.0.1" {
		errs = append(errs, "VIGILAGENT_REDIS_HOST must be set in production")
	}

	errs = append(errs, productionDBCredentialErrors(cfg.Database.Password, cfg.Database.SSLMode)...)

	if len(errs) > 0 {
		return fmt.Errorf("production configuration errors:\n  - %s", strings.Join(errs, "\n  - "))
	}

	return nil
}

// ValidateProductionEnv reads env vars directly for fast-fail checks before config is loaded.
// Returns an error instead of calling os.Exit so the caller decides how to handle it.
//
// Keys must match what viper actually binds (prefix VIGILAGENT_ + "." -> "_"):
// server.env -> VIGILAGENT_SERVER_ENV, auth.jwt_secret ->
// VIGILAGENT_AUTH_JWT_SECRET. The older VIGILAGENT_ENV / VIGILAGENT_JWT_SECRET
// names are still honoured as a fallback for deployments that exported them.
func ValidateProductionEnv() error {
	env := os.Getenv("VIGILAGENT_SERVER_ENV")
	if env == "" {
		env = os.Getenv("VIGILAGENT_ENV")
	}
	if env != "production" {
		return nil
	}

	jwtSecret := os.Getenv("VIGILAGENT_AUTH_JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = os.Getenv("VIGILAGENT_JWT_SECRET")
	}
	if jwtSecret == "" {
		return fmt.Errorf("FATAL: VIGILAGENT_AUTH_JWT_SECRET must be set in production")
	}
	if jwtSecret == "change-me-in-production" || jwtSecret == "secret" || jwtSecret == "default" {
		return fmt.Errorf("FATAL: VIGILAGENT_AUTH_JWT_SECRET must not be a default value in production")
	}
	if len(jwtSecret) < 32 {
		return fmt.Errorf("FATAL: VIGILAGENT_AUTH_JWT_SECRET must be at least 32 characters in production")
	}

	dbPassword := os.Getenv("VIGILAGENT_DATABASE_PASSWORD")
	dbSSLMode := os.Getenv("VIGILAGENT_DATABASE_SSLMODE")
	if errs := productionDBCredentialErrors(dbPassword, dbSSLMode); len(errs) > 0 {
		return fmt.Errorf("FATAL: %s", errs[0])
	}

	return nil
}

// productionDBCredentialErrors is the single source of truth for production DB
// credential and transport checks, shared by ValidateProduction (loaded config)
// and ValidateProductionEnv (fast-fail env scan).
func productionDBCredentialErrors(password, sslMode string) []string {
	// Unset values are intentionally deferred: Config.Validate() is the single
	// place that requires them to be present. These pre-load/quick checks only
	// reject values that are present but unsafe.
	var errs []string
	if password != "" && len(password) < 12 {
		errs = append(errs, "VIGILAGENT_DATABASE_PASSWORD must be at least 12 characters in production")
	}
	switch strings.ToLower(sslMode) {
	case "", "require", "verify-ca", "verify-full":
	case "disable":
		errs = append(errs, "VIGILAGENT_DATABASE_SSLMODE must not be 'disable' in production")
	default:
		errs = append(errs, "VIGILAGENT_DATABASE_SSLMODE must be one of require, verify-ca, verify-full in production")
	}
	return errs
}
