package scanner

import (
	"context"
	"testing"
)

func runGoAST(t *testing.T, filename, code string) []Finding {
	t.Helper()
	a := NewGoASTAnalyzer()
	if a == nil {
		t.Fatal("NewGoASTAnalyzer returned nil")
	}
	out, err := a.Analyze(context.Background(), Input{Language: "go", Code: code, Filename: filename})
	if err != nil {
		t.Fatalf("Analyze returned error: %v", err)
	}
	return out
}

func ruleIDs(findings []Finding) map[string]bool {
	got := make(map[string]bool, len(findings))
	for _, f := range findings {
		got[f.RuleID] = true
	}
	return got
}

func TestGoAST_DetectsVulnerable(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
	}{
		{
			name: "sql sprintf tainted",
			code: `package main
import (
	"database/sql"
	"fmt"
	"net/http"
)
func handler(db *sql.DB, req *http.Request) {
	db.Query(fmt.Sprintf("SELECT * FROM users WHERE name='%s'", req.FormValue("name")))
}`,
			rule: "goast_sql_sprintf",
		},
		{
			name: "exec tainted",
			code: `package main
import (
	"net/http"
	"os/exec"
)
func handler(req *http.Request) {
	exec.Command("sh", "-c", req.FormValue("cmd")).Run()
}`,
			rule: "goast_exec_tainted",
		},
		{
			name: "rows not closed",
			code: `package main
import "database/sql"
func list(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM users")
	if err != nil {
		return
	}
	for rows.Next() {
	}
}`,
			rule: "goast_rows_not_closed",
		},
		{
			name: "ssrf tainted",
			code: `package main
import (
	"net/http"
)
func fetch(r *http.Request) {
	http.Get(r.URL.Query().Get("url"))
}`,
			rule: "goast_ssrf_tainted",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runGoAST(t, "handler.go", tc.code))
			if !got[tc.rule] {
				t.Fatalf("expected %s to fire, got findings %v", tc.rule, got)
			}
		})
	}
}

func TestGoAST_SafeLookAlikes(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
	}{
		{
			name: "parameterized query",
			code: `package main
import "database/sql"
func get(db *sql.DB, id int) {
	_, err := db.Query("SELECT * FROM users WHERE id=$1", id)
	_ = err
}`,
			rule: "goast_sql_sprintf",
		},
		{
			name: "constant sprintf",
			code: `package main
import "fmt"
func q() {
	_ = fmt.Sprintf("SELECT * FROM users WHERE id=%d", 42)
}`,
			rule: "goast_sql_sprintf",
		},
		{
			name: "constant command",
			code: `package main
import "os/exec"
func run() {
	exec.Command("ls", "-la").Run()
}`,
			rule: "goast_exec_tainted",
		},
		{
			name: "deferred close",
			code: `package main
import "database/sql"
func list(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM users")
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
	}
}`,
			rule: "goast_rows_not_closed",
		},
		{
			name: "explicit close",
			code: `package main
import "database/sql"
func list(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM users")
	if err != nil {
		return
	}
	for rows.Next() {
	}
	rows.Close()
}`,
			rule: "goast_rows_not_closed",
		},
		{
			name: "constant url",
			code: `package main
import "net/http"
func fetch() {
	http.Get("https://example.com/status")
}`,
			rule: "goast_ssrf_tainted",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ruleIDs(runGoAST(t, "handler.go", tc.code))
			if got[tc.rule] {
				t.Fatalf("safe look-alike fired %s (findings %v)", tc.rule, got)
			}
		})
	}
}

func TestGoAST_NotGoFile_Skips(t *testing.T) {
	code := `cursor.execute("SELECT * FROM users WHERE id=%s" % uid)`
	out, err := NewGoASTAnalyzer().Analyze(context.Background(), Input{
		Language: "python",
		Code:     code,
		Filename: "app.py",
	})
	if err != nil {
		t.Fatalf("expected no error for non-Go input, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no findings for non-Go input, got %+v", out)
	}
}

func TestGoAST_UnparsableGo_Skips(t *testing.T) {
	out, err := NewGoASTAnalyzer().Analyze(context.Background(), Input{
		Language: "go",
		Code:     "package main\nfunc {",
		Filename: "broken.go",
	})
	if err != nil {
		t.Fatalf("expected no error for unparsable Go, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no findings for unparsable Go, got %+v", out)
	}
}

func TestGoAST_Available(t *testing.T) {
	a := NewGoASTAnalyzer()
	if !a.Available() {
		t.Fatal("goast analyzer should always be available")
	}
	if a.Name() != "goast" {
		t.Fatalf("expected analyzer name goast, got %q", a.Name())
	}
}

func TestGoAST_FindingsHaveMetadata(t *testing.T) {
	code := `package main
import (
	"database/sql"
	"fmt"
	"net/http"
)
func handler(db *sql.DB, req *http.Request) {
	db.Query(fmt.Sprintf("SELECT * FROM users WHERE name='%s'", req.FormValue("name")))
}`
	out := runGoAST(t, "handler.go", code)
	if len(out) == 0 {
		t.Fatal("expected at least one finding")
	}
	f := out[0]
	if f.CWE == "" || f.OWASP == "" {
		t.Errorf("expected CWE/OWASP metadata, got CWE=%q OWASP=%q", f.CWE, f.OWASP)
	}
	if f.Filename != "handler.go" || f.Line == 0 || f.Snippet == "" {
		t.Errorf("expected location metadata, got %+v", f)
	}
	if f.Fingerprint == "" {
		t.Error("expected fingerprint")
	}
}

func TestGoAST_TaintThroughHelper(t *testing.T) {
	code := `package main
import "database/sql"

func buildQuery(input string) string {
	return "SELECT * FROM users WHERE id = " + input
}

func handler(db *sql.DB, userInput string) {
	query := buildQuery(userInput)
	db.Query(query)
}`
	got := ruleIDs(runGoAST(t, "handler.go", code))
	if !got["goast_queryrow_tainted"] && !got["goast_exec_tainted"] {
		t.Fatalf("expected taint through helper to fire, got findings %v", got)
	}
}

func TestGoAST_QueryRowTainted(t *testing.T) {
	code := `package main
import "database/sql"

func handler(db *sql.DB, userInput string) {
	db.QueryRow("SELECT * FROM users WHERE id = " + userInput)
}`
	got := ruleIDs(runGoAST(t, "handler.go", code))
	if !got["goast_queryrow_tainted"] {
		t.Fatalf("expected QueryRow tainted to fire, got findings %v", got)
	}
}

func TestGoAST_ConditionalClose(t *testing.T) {
	code := `package main
import "database/sql"

func handler(db *sql.DB, cond bool) {
	rows, _ := db.Query("SELECT id FROM users")
	if cond {
		rows.Close()
	}
}`
	got := ruleIDs(runGoAST(t, "handler.go", code))
	if !got["goast_rows_not_closed"] {
		t.Fatalf("expected conditional close to fire, got findings %v", got)
	}
}

func TestGoAST_ConstantNotTainted(t *testing.T) {
	code := `package main
import "database/sql"

func handler(db *sql.DB) {
	query := "SELECT * FROM users"
	db.Exec(query)
}`
	got := ruleIDs(runGoAST(t, "handler.go", code))
	if got["goast_exec_tainted"] || got["goast_queryrow_tainted"] {
		t.Fatalf("constant query should not be tainted, got findings %v", got)
	}
}

func TestGoAST_SafeLookAlike_Parameterized(t *testing.T) {
	code := `package main
import "database/sql"

func handler(db *sql.DB, userInput string) {
	db.Exec("SELECT * FROM users WHERE id = ?", userInput)
}`
	got := ruleIDs(runGoAST(t, "handler.go", code))
	if got["goast_exec_tainted"] || got["goast_queryrow_tainted"] {
		t.Fatalf("parameterized query should not be tainted, got findings %v", got)
	}
}
