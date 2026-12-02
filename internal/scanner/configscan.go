package scanner

import (
	"context"
	"regexp"
	"strings"
)

// ConfigAnalyzer scans infrastructure and configuration files — Dockerfiles,
// Terraform, and YAML — for misconfigurations and plaintext secrets that the
// language analyzers never see.
type ConfigAnalyzer struct{}

// NewConfigAnalyzer returns the config/IaC analyzer. It is always available and
// self-skips files whose name or content does not match a supported format.
func NewConfigAnalyzer() Analyzer { return &ConfigAnalyzer{} }

func (c *ConfigAnalyzer) Name() string    { return "config" }
func (c *ConfigAnalyzer) Available() bool { return true }

var (
	tfPublicACLRe   = regexp.MustCompile(`(?i)\bacl\s*=\s*"public-(?:read|read-write)"`)
	tfPublicFlagRe  = regexp.MustCompile(`(?im)^\s*public\s*=\s*true\b`)
	yamlSecretKeyRe = regexp.MustCompile(`(?i)^\s*["']?([a-z0-9_.-]*(?:password|passwd|secret|api[_-]?key|access[_-]?key|token)[a-z0-9_.-]*)["']?\s*:\s*(.*)$`)
	yamlKeyRe       = regexp.MustCompile(`^\s*[\w.-]+\s*:`)
)

// Analyze dispatches on filename, then verifies the content plausibly matches
// the format before reporting anything.
func (c *ConfigAnalyzer) Analyze(ctx context.Context, in Input) ([]Finding, error) {
	base, lower := configBaseName(in.Filename)
	if base == "" {
		return nil, nil
	}

	switch {
	case strings.HasPrefix(base, "Dockerfile") || strings.HasSuffix(lower, ".dockerfile"):
		return scanDockerfile(in.Code, in.Filename), nil
	case strings.HasSuffix(lower, ".tf"):
		return scanTerraform(in.Code, in.Filename), nil
	case strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml"):
		return scanYAML(in.Code, in.Filename), nil
	}
	return nil, nil
}

// configBaseName returns the final path element and its lowercase form.
func configBaseName(filename string) (base, lower string) {
	norm := strings.ReplaceAll(filename, "\\", "/")
	if norm == "" {
		return "", ""
	}
	if i := strings.LastIndex(norm, "/"); i >= 0 {
		norm = norm[i+1:]
	}
	return norm, strings.ToLower(norm)
}

// configRule holds static metadata for a config rule.
type configRule struct {
	id       string
	severity Severity
	category string
	title    string
	message  string
	fix      string
	cwe      string
	owasp    string
}

var (
	ruleDockerfileRootUser = configRule{
		id:       "dockerfile_root_user",
		severity: SeverityHigh,
		category: "permissions",
		title:    "Container runs as root",
		message:  "The Dockerfile does not switch to a non-root user, so the container process runs with root privileges.",
		fix:      "Add a non-root `USER` after creating it (e.g. `USER app` or `USER 1000:1000`).",
		cwe:      "CWE-250",
		owasp:    "A05:2021",
	}
	ruleDockerfileLatestTag = configRule{
		id:       "dockerfile_latest_tag",
		severity: SeverityMedium,
		category: "supply_chain",
		title:    "Base image is not pinned",
		message:  "The base image uses the mutable `latest` tag or no tag, so builds are not reproducible.",
		fix:      "Pin the base image to a specific version or digest (e.g. `ubuntu:22.04` or `@sha256:...`).",
		cwe:      "CWE-1104",
		owasp:    "A06:2021",
	}
	ruleTFPublicBucket = configRule{
		id:       "tf_public_bucket",
		severity: SeverityHigh,
		category: "misconfiguration",
		title:    "Publicly accessible storage bucket",
		message:  "A storage bucket is configured for public access, exposing its contents to the internet.",
		fix:      "Use a private ACL and block public access unless the bucket is intentionally public.",
		cwe:      "CWE-732",
		owasp:    "A01:2021",
	}
	ruleYAMLPlaintextSecret = configRule{
		id:       "yaml_plaintext_secret",
		severity: SeverityHigh,
		category: "secrets",
		title:    "Plaintext secret in YAML",
		message:  "A credential is stored as a plaintext literal in YAML instead of an injected secret.",
		fix:      "Reference an environment variable or secret manager (e.g. `${DB_PASSWORD}`) instead of a literal.",
		cwe:      "CWE-798",
		owasp:    "A07:2021",
	}
)

// configFinding builds a finding for a config rule at a source line.
func configFinding(rule configRule, line int, lines []string, filename string) Finding {
	snippet := ""
	if line > 0 && line <= len(lines) {
		snippet = strings.TrimSpace(lines[line-1])
	}
	return Finding{
		RuleID:      rule.id,
		Analyzers:   []string{"config"},
		Severity:    rule.severity,
		Category:    rule.category,
		Title:       rule.title,
		Message:     rule.message,
		Filename:    filename,
		Line:        line,
		Snippet:     snippet,
		Fix:         rule.fix,
		CWE:         rule.cwe,
		OWASP:       rule.owasp,
		Fingerprint: ComputeFingerprint(filename, line, snippet, rule.id),
	}
}

// scanDockerfile reports root-user and unpinned-base-image findings.
func scanDockerfile(code, filename string) []Finding {
	lines := strings.Split(code, "\n")

	firstFromLine := 0
	hasUser := false
	rootUserLine := 0

	var out []Finding
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(stripInlineComment(line))
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		instruction := strings.ToUpper(fields[0])

		switch instruction {
		case "FROM":
			if firstFromLine == 0 {
				firstFromLine = i + 1
			}
			if image, ok := dockerfileImage(fields[1:]); ok && !dockerfileImagePinned(image) {
				out = append(out, configFinding(ruleDockerfileLatestTag, i+1, lines, filename))
			}
		case "USER":
			hasUser = true
			if len(fields) > 1 && dockerfileUserIsRoot(fields[1]) && rootUserLine == 0 {
				rootUserLine = i + 1
			}
		}
	}

	// A Dockerfile that never declares FROM is not a Dockerfile we understand.
	if firstFromLine == 0 {
		return nil
	}

	switch {
	case rootUserLine > 0:
		out = append(out, configFinding(ruleDockerfileRootUser, rootUserLine, lines, filename))
	case !hasUser:
		out = append(out, configFinding(ruleDockerfileRootUser, firstFromLine, lines, filename))
	}
	return out
}

// stripInlineComment removes a trailing `# comment` from a Dockerfile
// instruction. Quoted values are left alone.
func stripInlineComment(line string) string {
	inSingle, inDouble := false, false
	for i, r := range line {
		switch r {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return line[:i]
			}
		}
	}
	return line
}

// dockerfileImage extracts the image reference from FROM arguments, skipping
// platform flags and the trailing `AS <stage>` clause.
func dockerfileImage(args []string) (string, bool) {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			continue
		}
		if strings.EqualFold(arg, "AS") {
			break
		}
		return arg, true
	}
	return "", false
}

// dockerfileImagePinned reports whether an image reference has an immutable
// tag or digest.
func dockerfileImagePinned(image string) bool {
	if image == "" || strings.EqualFold(image, "scratch") {
		return true
	}
	if strings.Contains(image, "$") {
		return true // dynamic base image; cannot judge
	}
	if strings.Contains(image, "@") {
		return true // digest-pinned
	}
	name := image
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	colon := strings.Index(name, ":")
	if colon < 0 {
		return false // no tag
	}
	return !strings.EqualFold(name[colon+1:], "latest")
}

// dockerfileUserIsRoot reports whether a USER value resolves to root.
func dockerfileUserIsRoot(value string) bool {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return false
	}
	if v == "root" || strings.HasPrefix(v, "root:") {
		return true
	}
	if i := strings.Index(v, ":"); i >= 0 {
		v = v[:i]
	}
	return v == "0"
}

// scanTerraform reports publicly accessible buckets in .tf files.
func scanTerraform(code, filename string) []Finding {
	if !looksLikeTerraform(code) {
		return nil
	}
	lines := strings.Split(code, "\n")
	var out []Finding
	for i, line := range lines {
		if tfPublicACLRe.MatchString(line) || tfPublicFlagRe.MatchString(line) {
			out = append(out, configFinding(ruleTFPublicBucket, i+1, lines, filename))
		}
	}
	return out
}

// looksLikeTerraform reports whether the content contains a Terraform block.
func looksLikeTerraform(code string) bool {
	for _, token := range []string{"resource ", "provider ", "terraform {", "variable ", "module ", "locals {"} {
		if strings.Contains(code, token) {
			return true
		}
	}
	return false
}

// scanYAML reports plaintext credentials in YAML files.
func scanYAML(code, filename string) []Finding {
	if !looksLikeYAML(code) {
		return nil
	}
	lines := strings.Split(code, "\n")
	var out []Finding
	for i, line := range lines {
		if yamlPlaintextSecret(line) {
			out = append(out, configFinding(ruleYAMLPlaintextSecret, i+1, lines, filename))
		}
	}
	return out
}

// looksLikeYAML reports whether the content has at least one `key:` line.
func looksLikeYAML(code string) bool {
	for _, line := range strings.Split(code, "\n") {
		if yamlKeyRe.MatchString(line) {
			return true
		}
	}
	return false
}

// yamlPlaintextSecret reports whether a YAML line assigns a literal credential.
func yamlPlaintextSecret(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return false
	}
	m := yamlSecretKeyRe.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	key := strings.ToLower(m[1])
	// Policy/metadata keys that merely mention a credential are not secrets.
	for _, marker := range []string{
		"file", "path", "ref", "url", "uri", "name", "length", "min", "max",
		"policy", "enabled", "required", "regex", "pattern", "ttl", "expiry",
		"expires", "count", "attempts", "type", "format", "algorithm",
	} {
		if strings.Contains(key, marker) {
			return false
		}
	}

	value := strings.TrimSpace(m[2])
	if value == "" || strings.HasPrefix(value, "#") {
		return false
	}
	value = strings.Trim(value, `"'`)
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	switch strings.ToLower(value) {
	case "null", "~", "{}", "[]", "true", "false":
		return false
	}
	if strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") ||
		strings.HasPrefix(value, "$") || strings.HasPrefix(value, "*") || strings.HasPrefix(value, "&") {
		return false
	}
	if strings.Contains(value, "${") || strings.Contains(value, "{{") || strings.HasPrefix(value, "env(") {
		return false
	}
	return true
}
