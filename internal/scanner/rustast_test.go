package scanner

import (
	"context"
	"testing"
)

func runRustAST(t *testing.T, filename, code string) []Finding {
	t.Helper()
	a := NewRustASTAnalyzer()
	if a == nil {
		t.Fatal("NewRustASTAnalyzer returned nil")
	}
	out, err := a.Analyze(context.Background(), Input{Language: "rust", Code: code, Filename: filename})
	if err != nil {
		t.Fatalf("Analyze returned error: %v", err)
	}
	return out
}

func rustRuleIDs(findings []Finding) map[string]bool {
	got := make(map[string]bool, len(findings))
	for _, f := range findings {
		got[f.RuleID] = true
	}
	return got
}

func TestRustAST_DetectsVulnerable(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
	}{
		{
			name: "sql injection via format!",
			code: `use sqlx::Row;

async fn get_user(pool: &sqlx::Pool<sqlx::Postgres>, user_input: &str) -> Result<User, sqlx::Error> {
    let query = format!("SELECT * FROM users WHERE id = {}", user_input);
    sqlx::query(&query).fetch_one(pool).await
}`,
			rule: "rust_sql_injection",
		},
		{
			name: "command injection via Command::new with user input",
			code: `use std::process::Command;

fn execute(user_input: &str) -> std::io::Result<std::process::Output> {
    Command::new("sh")
        .arg("-c")
        .arg(user_input)
        .output()
}`,
			rule: "rust_command_injection",
		},
		{
			name: "unsafe deserialization with serde_json::from_str",
			code: `use serde_json;

fn parse_user(input: &str) -> Result<User, serde_json::Error> {
    serde_json::from_str(input)
}`,
			rule: "rust_unsafe_deserialization",
		},
		{
			name: "hardcoded secret",
			code: `const API_KEY: &str = "sk_live_PLACEHOLDER_REPLACE_WITH_REAL_KEY";
let password = "super-secret-password-2024";`,
			rule: "rust_hardcoded_secret",
		},
		{
			name: "unwrap on Result from external input",
			code: `use std::fs;

fn read_config(path: &str) -> String {
    fs::read_to_string(path).unwrap()
}`,
			rule: "rust_unwrap_expect_panic",
		},
		{
			name: "path traversal via fs::read_to_string",
			code: `use std::fs;

fn read_file(user_path: &str) -> std::io::Result<String> {
    fs::read_to_string(user_path)
}`,
			rule: "rust_path_traversal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rustRuleIDs(runRustAST(t, "handler.rs", tc.code))
			if !got[tc.rule] {
				t.Fatalf("expected %s to fire, got findings %v", tc.rule, got)
			}
		})
	}
}

func TestRustAST_SafeLookAlikes(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
	}{
		{
			name: "parameterized query with sqlx::query!",
			code: `use sqlx::Row;

async fn get_user(pool: &sqlx::Pool<sqlx::Postgres>, user_id: i32) -> Result<User, sqlx::Error> {
    sqlx::query!("SELECT * FROM users WHERE id = $1", user_id)
        .fetch_one(pool)
        .await
}`,
			rule: "rust_sql_injection",
		},
		{
			name: "constant command with fixed arguments",
			code: `use std::process::Command;

fn get_git_status() -> std::io::Result<std::process::Output> {
    Command::new("git")
        .arg("status")
        .arg("--porcelain")
        .output()
}`,
			rule: "rust_command_injection",
		},
		{
			name: "deserialization with schema validation",
			code: `use serde::{Deserialize, Validate};
use validator::Validate;

#[derive(Deserialize, Validate)]
struct UserInput {
    #[validate(length(min = 1, max = 100))]
    name: String,
    #[validate(email)]
    email: String,
}

fn parse_user(input: &str) -> Result<UserInput, serde_json::Error> {
    let user: UserInput = serde_json::from_str(input)?;
    user.validate()?;
    Ok(user)
}`,
			rule: "rust_unsafe_deserialization",
		},
		{
			name: "path validation with clean",
			code: `use std::fs;
use std::path::Path;

fn read_file(user_path: &str) -> std::io::Result<String> {
    let path = Path::new(user_path);
    let clean_path = path.clean();
    // Additional validation: ensure path is within allowed directory
    fs::read_to_string(clean_path)
}`,
			rule: "rust_path_traversal",
		},
		{
			name: "no unwrap on external Result - proper error handling",
			code: `use std::fs;

fn read_config(path: &str) -> Result<String, std::io::Error> {
    fs::read_to_string(path)
}`,
			rule: "rust_unwrap_expect_panic",
		},
		{
			name: "expect with proper context (not external input)",
			code: `fn calculate() -> i32 {
    let result = 10_i32.checked_div(2).expect("division by zero is impossible here");
    result
}`,
			rule: "rust_unwrap_expect_panic",
		},
		{
			name: "no hardcoded secret - uses env var",
			code: `use std::env;

fn get_api_key() -> String {
    env::var("API_KEY").expect("API_KEY must be set")
}`,
			rule: "rust_hardcoded_secret",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rustRuleIDs(runRustAST(t, "handler.rs", tc.code))
			if got[tc.rule] {
				t.Fatalf("safe look-alike fired %s (findings %v)", tc.rule, got)
			}
		})
	}
}

func TestRustAST_NotRustFile_Skips(t *testing.T) {
	code := `format!("SELECT * FROM users WHERE id = {}", user_input)`
	out, err := NewRustASTAnalyzer().Analyze(context.Background(), Input{
		Language: "python",
		Code:     code,
		Filename: "app.py",
	})
	if err != nil {
		t.Fatalf("expected no error for non-Rust input, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no findings for non-Rust input, got %+v", out)
	}
}

func TestRustAST_Available(t *testing.T) {
	a := NewRustASTAnalyzer()
	if !a.Available() {
		t.Fatal("rustast analyzer should always be available")
	}
	if a.Name() != "rustast" {
		t.Fatalf("expected analyzer name rustast, got %q", a.Name())
	}
}

func TestRustAST_FindingsHaveMetadata(t *testing.T) {
	code := `const API_KEY: &str = "sk_live_PLACEHOLDER_REPLACE_WITH_REAL_KEY";`
	out := runRustAST(t, "config.rs", code)
	if len(out) == 0 {
		t.Fatal("expected at least one finding")
	}
	f := out[0]
	if f.CWE == "" || f.OWASP == "" {
		t.Errorf("expected CWE/OWASP metadata, got CWE=%q OWASP=%q", f.CWE, f.OWASP)
	}
	if f.Filename != "config.rs" || f.Line == 0 || f.Snippet == "" {
		t.Errorf("expected location metadata, got %+v", f)
	}
	if f.Fingerprint == "" {
		t.Error("expected fingerprint")
	}
	if f.Confidence < 0.65 || f.Confidence > 0.75 {
		t.Errorf("expected confidence around 0.70, got %.2f", f.Confidence)
	}
}
