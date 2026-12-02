package scanner

import (
	"context"
	"testing"
)

func runPyAST(t *testing.T, filename, code string) []Finding {
	t.Helper()
	a := NewPyASTAnalyzer()
	if a == nil {
		t.Fatal("NewPyASTAnalyzer returned nil")
	}
	out, err := a.Analyze(context.Background(), Input{Language: "python", Code: code, Filename: filename})
	if err != nil {
		t.Fatalf("Analyze returned error: %v", err)
	}
	return out
}

func pyastRuleIDs(findings []Finding) map[string]bool {
	got := make(map[string]bool, len(findings))
	for _, f := range findings {
		got[f.RuleID] = true
	}
	return got
}

func TestPyAST_DetectsVulnerable(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
		line int
	}{
		{
			name: "subprocess.run with shell=True and user input",
			code: `import subprocess
from flask import request

def ping():
    host = request.args.get("host")
    return subprocess.run("ping -c 1 " + host, shell=True)`,
			rule: "python_command_injection",
			line: 5,
		},
		{
			name: "subprocess.Popen with shell=True",
			code: `import subprocess

def run_cmd(user_input):
    return subprocess.Popen("sh -c " + user_input, shell=True)`,
			rule: "python_command_injection",
			line: 4,
		},
		{
			name: "eval with user input",
			code: `from flask import request

def calculate():
    return eval(request.form["expr"])`,
			rule: "python_eval_injection",
			line: 4,
		},
		{
			name: "exec with user input",
			code: `import sys

def run_code():
    exec(sys.argv[1])`,
			rule: "python_eval_injection",
			line: 4,
		},
		{
			name: "pickle.loads with untrusted data",
			code: `import pickle

def load_session(raw):
    return pickle.loads(raw)`,
			rule: "python_pickle_deserialization",
			line: 4,
		},
		{
			name: "yaml.load without safe Loader",
			code: `import yaml

def load_config(stream):
    return yaml.load(stream)`,
			rule: "python_yaml_unsafe_load",
			line: 4,
		},
		{
			name: "SQL injection via f-string",
			code: `def find_user(cursor, email):
    cursor.execute(f"SELECT id FROM users WHERE email = {email}")
    return cursor.fetchone()`,
			rule: "python_sql_injection",
			line: 2,
		},
		{
			name: "SQL injection via %-formatting",
			code: `def find_user(cursor, user_id):
    cursor.execute("SELECT id FROM users WHERE id = %s" % user_id)
    return cursor.fetchone()`,
			rule: "python_sql_injection",
			line: 2,
		},
		{
			name: "hardcoded password",
			code: `password = "super-secret-password-2024"`,
			rule: "python_hardcoded_secret",
			line: 1,
		},
		{
			name: "hardcoded api_key",
			code: `api_key = "sk_live_PLACEHOLDER_REPLACE_WITH_REAL_KEY"`,
			rule: "python_hardcoded_secret",
			line: 1,
		},
		{
			name: "hardcoded secret",
			code: `secret = "my-super-secret-key-12345"`,
			rule: "python_hardcoded_secret",
			line: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runPyAST(t, "handler.py", tc.code)
			found := false
			for _, f := range got {
				if f.RuleID == tc.rule {
					found = true
					// Check line number ±1
					if f.Line < tc.line-1 || f.Line > tc.line+1 {
						t.Errorf("expected line %d ±1, got %d", tc.line, f.Line)
					}
					break
				}
			}
			if !found {
				t.Fatalf("expected %s to fire, got findings: %v", tc.rule, pyastRuleIDs(got))
			}
		})
	}
}

func TestPyAST_SafeLookAlikes(t *testing.T) {
	cases := []struct {
		name string
		code string
		rule string
	}{
		{
			name: "parameterized SQL query with %s",
			code: `def find_user(cursor, user_id):
    cursor.execute("SELECT id FROM users WHERE id = %s", (user_id,))
    return cursor.fetchone()`,
			rule: "python_sql_injection",
		},
		{
			name: "subprocess.run with list and shell=False",
			code: `import subprocess

def run_tests():
    return subprocess.run(["pytest", "-q"], shell=False, check=True)`,
			rule: "python_command_injection",
		},
		{
			name: "ast.literal_eval for safe parsing",
			code: `import ast

def parse_literal(payload):
    return ast.literal_eval(payload)`,
			rule: "python_eval_injection",
		},
		{
			name: "yaml.safe_load",
			code: `import yaml

def load_config(stream):
    return yaml.safe_load(stream)`,
			rule: "python_yaml_unsafe_load",
		},
		{
			name: "yaml.load with SafeLoader",
			code: `import yaml

def load_config(stream):
    return yaml.load(stream, Loader=yaml.SafeLoader)`,
			rule: "python_yaml_unsafe_load",
		},
		{
			name: "json.loads for safe parsing",
			code: `import json

def parse_json(data):
    return json.loads(data)`,
			rule: "python_pickle_deserialization",
		},
		{
			name: "constant api_key from env",
			code: `import os
api_key = os.getenv("API_KEY")`,
			rule: "python_hardcoded_secret",
		},
		{
			name: "constant password from env",
			code: `import os
password = os.getenv("DB_PASSWORD")`,
			rule: "python_hardcoded_secret",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runPyAST(t, "handler.py", tc.code)
			for _, f := range got {
				if f.RuleID == tc.rule {
					t.Fatalf("safe look-alike fired %s (findings %v)", tc.rule, pyastRuleIDs(got))
				}
			}
		})
	}
}

func TestPyAST_NotPythonFile_Skips(t *testing.T) {
	code := `func main() { fmt.Println("hello") }`
	out, err := NewPyASTAnalyzer().Analyze(context.Background(), Input{
		Language: "go",
		Code:     code,
		Filename: "main.go",
	})
	if err != nil {
		t.Fatalf("expected no error for non-Python input, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no findings for non-Python input, got %+v", out)
	}
}

func TestPyAST_UnparsablePython_Skips(t *testing.T) {
	out, err := NewPyASTAnalyzer().Analyze(context.Background(), Input{
		Language: "python",
		Code:     "def foo(:\n    pass",
		Filename: "broken.py",
	})
	if err != nil {
		t.Fatalf("expected no error for unparsable Python, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no findings for unparsable Python, got %+v", out)
	}
}

func TestPyAST_Available(t *testing.T) {
	a := NewPyASTAnalyzer()
	if !a.Available() {
		t.Fatal("pyast analyzer should always be available")
	}
	if a.Name() != "pyast" {
		t.Fatalf("expected analyzer name pyast, got %q", a.Name())
	}
}

func TestPyAST_FindingsHaveMetadata(t *testing.T) {
	code := `import subprocess
from flask import request

def ping():
    host = request.args.get("host")
    return subprocess.run("ping -c 1 " + host, shell=True)`
	out := runPyAST(t, "handler.py", code)
	if len(out) == 0 {
		t.Fatal("expected at least one finding")
	}
	f := out[0]
	if f.CWE == "" || f.OWASP == "" {
		t.Errorf("expected CWE/OWASP metadata, got CWE=%q OWASP=%q", f.CWE, f.OWASP)
	}
	if f.Filename != "handler.py" || f.Line == 0 || f.Snippet == "" {
		t.Errorf("expected location metadata, got %+v", f)
	}
	if f.Fingerprint == "" {
		t.Error("expected fingerprint")
	}
	if f.Confidence < 0.05 || f.Confidence > 0.99 {
		t.Errorf("confidence out of range: %v", f.Confidence)
	}
	if len(f.RuleAliases) == 0 {
		t.Error("expected RuleAliases for cross-analyzer correlation")
	}
}

func TestPyAST_CommandInjectionSubprocessCall(t *testing.T) {
	code := `import subprocess

def run(user_input):
    subprocess.call("ls " + user_input, shell=True)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_command_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_command_injection for subprocess.call, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_CommandInjectionCheckOutput(t *testing.T) {
	code := `import subprocess

def get_output(cmd):
    return subprocess.check_output(cmd, shell=True)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_command_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_command_injection for subprocess.check_output, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_PickleLoad(t *testing.T) {
	code := `import pickle

def load(data):
    return pickle.load(data)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_pickle_deserialization" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_pickle_deserialization for pickle.load, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_cPickleLoads(t *testing.T) {
	code := `import cPickle

def load(data):
    return cPickle.loads(data)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_pickle_deserialization" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_pickle_deserialization for cPickle.loads, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_SQLInjectionExplicitConcat(t *testing.T) {
	code := `def query(cursor, name):
    cursor.execute("SELECT * FROM users WHERE name = '" + name + "'")`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_sql_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_sql_injection for string concat, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_MultipleFindings(t *testing.T) {
	code := `import subprocess
import pickle
from flask import request

def ping():
    host = request.args.get("host")
    subprocess.run("ping " + host, shell=True)

def load(raw):
    return pickle.loads(raw)

password = "hardcoded-secret"`
	got := runPyAST(t, "handler.py", code)
	expected := map[string]bool{
		"python_command_injection":      true,
		"python_pickle_deserialization": true,
		"python_hardcoded_secret":       true,
	}
	for rule := range expected {
		found := false
		for _, f := range got {
			if f.RuleID == rule {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected %s to fire, got %v", rule, pyastRuleIDs(got))
		}
	}
}

func TestPyAST_NestedFunction(t *testing.T) {
	code := `def outer():
    import subprocess
    def inner(user):
        subprocess.run("cmd " + user, shell=True)
    return inner`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_command_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_command_injection in nested function, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_AsyncFunction(t *testing.T) {
	code := `import subprocess

async def run_async(cmd):
    subprocess.run(cmd, shell=True)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_command_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_command_injection in async function, got %v", pyastRuleIDs(got))
	}
}

func TestPyAST_ClassMethod(t *testing.T) {
	code := `import subprocess

class Runner:
    def execute(self, cmd):
        subprocess.run(cmd, shell=True)`
	got := runPyAST(t, "handler.py", code)
	found := false
	for _, f := range got {
		if f.RuleID == "python_command_injection" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected python_command_injection in class method, got %v", pyastRuleIDs(got))
	}
}
