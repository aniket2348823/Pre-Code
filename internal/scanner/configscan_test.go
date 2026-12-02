package scanner

import (
	"context"
	"testing"
)

func runConfig(t *testing.T, filename, code string) []Finding {
	t.Helper()
	a := NewConfigAnalyzer()
	if a == nil {
		t.Fatal("NewConfigAnalyzer returned nil")
	}
	out, err := a.Analyze(context.Background(), Input{Code: code, Filename: filename})
	if err != nil {
		t.Fatalf("Analyze returned error: %v", err)
	}
	return out
}

func TestConfig_DockerfileRootUser(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		code     string
		want     bool
	}{
		{
			name:     "explicit root",
			filename: "Dockerfile",
			code:     "FROM alpine:3.19\nUSER root\nCMD [\"sh\"]\n",
			want:     true,
		},
		{
			name:     "no user directive",
			filename: "Dockerfile",
			code:     "FROM alpine:3.19\nCMD [\"sh\"]\n",
			want:     true,
		},
		{
			name:     "uid zero",
			filename: "Dockerfile",
			code:     "FROM alpine:3.19\nUSER 0:0\n",
			want:     true,
		},
		{
			name:     "non-root user",
			filename: "Dockerfile",
			code:     "FROM alpine:3.19\nUSER app\nCMD [\"app\"]\n",
			want:     false,
		},
		{
			name:     "numeric non-root user",
			filename: "Dockerfile.prod",
			code:     "FROM alpine:3.19\nUSER 1000:1000\n",
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runConfig(t, tc.filename, tc.code))
			if got["dockerfile_root_user"] != tc.want {
				t.Fatalf("dockerfile_root_user fired=%v, want %v (findings %v)", got["dockerfile_root_user"], tc.want, got)
			}
		})
	}
}

func TestConfig_DockerfileLatestTag(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		code     string
		want     bool
	}{
		{
			name:     "latest tag",
			filename: "Dockerfile",
			code:     "FROM ubuntu:latest\nUSER app\n",
			want:     true,
		},
		{
			name:     "missing tag",
			filename: "Dockerfile",
			code:     "FROM ubuntu\nUSER app\n",
			want:     true,
		},
		{
			name:     "pinned tag",
			filename: "Dockerfile",
			code:     "FROM ubuntu:22.04\nUSER app\n",
			want:     false,
		},
		{
			name:     "pinned digest",
			filename: "Dockerfile",
			code:     "FROM ubuntu@sha256:abc123\nUSER app\n",
			want:     false,
		},
		{
			name:     "registry with port and pinned tag",
			filename: "Dockerfile",
			code:     "FROM registry.local:5000/app:1.2.3\nUSER app\n",
			want:     false,
		},
		{
			name:     "scratch base",
			filename: "Dockerfile",
			code:     "FROM scratch\nUSER app\n",
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runConfig(t, tc.filename, tc.code))
			if got["dockerfile_latest_tag"] != tc.want {
				t.Fatalf("dockerfile_latest_tag fired=%v, want %v (findings %v)", got["dockerfile_latest_tag"], tc.want, got)
			}
		})
	}
}

func TestConfig_TerraformPublicBucket(t *testing.T) {
	cases := []struct {
		name string
		code string
		want bool
	}{
		{
			name: "public read acl",
			code: `resource "aws_s3_bucket" "assets" {
  bucket = "assets"
  acl    = "public-read"
}`,
			want: true,
		},
		{
			name: "public read write acl",
			code: `resource "aws_s3_bucket" "assets" {
  acl = "public-read-write"
}`,
			want: true,
		},
		{
			name: "gcs public flag",
			code: `resource "google_storage_bucket" "assets" {
  name   = "assets"
  public = true
}`,
			want: true,
		},
		{
			name: "private acl",
			code: `resource "aws_s3_bucket" "assets" {
  bucket = "assets"
  acl    = "private"
}`,
			want: false,
		},
		{
			name: "public access block",
			code: `resource "aws_s3_bucket_public_access_block" "assets" {
  block_public_acls = true
}`,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runConfig(t, "main.tf", tc.code))
			if got["tf_public_bucket"] != tc.want {
				t.Fatalf("tf_public_bucket fired=%v, want %v (findings %v)", got["tf_public_bucket"], tc.want, got)
			}
		})
	}
}

func TestConfig_YAMLPlaintextSecret(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		code     string
		want     bool
	}{
		{
			name:     "plaintext password",
			filename: "config.yaml",
			code:     "database:\n  host: localhost\n  password: hunter2\n",
			want:     true,
		},
		{
			name:     "plaintext api key",
			filename: "config.yml",
			code:     "service:\n  api_key: sk-live-abc123\n",
			want:     true,
		},
		{
			name:     "quoted plaintext token",
			filename: "config.yaml",
			code:     "auth:\n  token: \"abcdef123456\"\n",
			want:     true,
		},
		{
			name:     "env interpolation",
			filename: "config.yaml",
			code:     "database:\n  password: ${DB_PASSWORD}\n",
			want:     false,
		},
		{
			name:     "template interpolation",
			filename: "config.yaml",
			code:     "database:\n  password: \"{{ .Values.dbPassword }}\"\n",
			want:     false,
		},
		{
			name:     "null secret",
			filename: "config.yaml",
			code:     "database:\n  password: null\n",
			want:     false,
		},
		{
			name:     "empty secret",
			filename: "config.yaml",
			code:     "database:\n  password: \"\"\n",
			want:     false,
		},
		{
			name:     "nested mapping only",
			filename: "config.yaml",
			code:     "database:\n  password:\n    env: DB_PASSWORD\n",
			want:     false,
		},
		{
			name:     "no secret keys",
			filename: "config.yaml",
			code:     "server:\n  host: localhost\n  port: 8080\n",
			want:     false,
		},
		{
			name:     "password policy metadata",
			filename: "config.yaml",
			code:     "security:\n  password_min_length: 12\n  password_required: true\n",
			want:     false,
		},
		{
			name:     "token ttl metadata",
			filename: "config.yaml",
			code:     "auth:\n  token_ttl: 3600\n  secret_name: app-secret\n",
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runConfig(t, tc.filename, tc.code))
			if got["yaml_plaintext_secret"] != tc.want {
				t.Fatalf("yaml_plaintext_secret fired=%v, want %v (findings %v)", got["yaml_plaintext_secret"], tc.want, got)
			}
		})
	}
}

func TestConfig_SkipsOtherFileTypes(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		code     string
	}{
		{name: "go file", filename: "main.go", code: "FROM ubuntu\nUSER root\n"},
		{name: "python file", filename: "app.py", code: "password: hunter2\n"},
		{name: "markdown file", filename: "README.md", code: "password: hunter2\n"},
		{name: "no filename", filename: "", code: "FROM ubuntu\nUSER root\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out := runConfig(t, tc.filename, tc.code); len(out) != 0 {
				t.Fatalf("expected no findings for %s, got %+v", tc.filename, out)
			}
		})
	}
}

func TestConfig_SkipsContentThatDoesNotMatchFormat(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		code     string
	}{
		{name: "dockerfile without from", filename: "Dockerfile", code: "hello world\nUSER root\n"},
		{name: "tf without blocks", filename: "main.tf", code: "acl = \"public-read\"\n"},
		{name: "yaml without keys", filename: "config.yaml", code: "just some text\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out := runConfig(t, tc.filename, tc.code); len(out) != 0 {
				t.Fatalf("expected no findings for non-matching content, got %+v", out)
			}
		})
	}
}

func TestConfig_Available(t *testing.T) {
	a := NewConfigAnalyzer()
	if !a.Available() {
		t.Fatal("config analyzer should always be available")
	}
	if a.Name() != "config" {
		t.Fatalf("expected analyzer name config, got %q", a.Name())
	}
}

func TestConfig_FindingsHaveMetadata(t *testing.T) {
	out := runConfig(t, "Dockerfile", "FROM ubuntu:latest\nUSER root\n")
	if len(out) == 0 {
		t.Fatal("expected findings")
	}
	for _, f := range out {
		if f.Filename != "Dockerfile" || f.Line == 0 || f.Snippet == "" {
			t.Errorf("expected location metadata, got %+v", f)
		}
		if f.CWE == "" || f.OWASP == "" {
			t.Errorf("expected CWE/OWASP metadata, got CWE=%q OWASP=%q", f.CWE, f.OWASP)
		}
		if f.Fingerprint == "" {
			t.Error("expected fingerprint")
		}
		if len(f.Analyzers) != 1 || f.Analyzers[0] != "config" {
			t.Errorf("expected analyzers [config], got %v", f.Analyzers)
		}
	}
}
