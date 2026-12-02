package scanner

import (
	"context"
	"strings"

	"github.com/tamnd/gopapy/v2/parser2"
)

// PyASTAnalyzer finds Python defects using AST analysis.
type PyASTAnalyzer struct{}

// NewPyASTAnalyzer returns the Python AST analyzer. It is always available;
// it self-skips non-Python or unparsable input.
func NewPyASTAnalyzer() Analyzer { return &PyASTAnalyzer{} }

func (p *PyASTAnalyzer) Name() string    { return "pyast" }
func (p *PyASTAnalyzer) Available() bool { return true }

// looksLikePython reports whether the input is plausibly Python source.
func looksLikePython(in Input) bool {
	if in.Language != "" && !strings.EqualFold(in.Language, "python") {
		return false
	}
	if in.Filename != "" && in.Language == "" {
		return strings.HasSuffix(strings.ToLower(in.Filename), ".py")
	}
	return true
}

// pyastRule describes one AST rule's static metadata.
type pyastRule struct {
	id       string
	severity Severity
	category string
	title    string
	message  string
	fix      string
	cwe      string
	owasp    string
}

var pyastRules = []pyastRule{
	{
		id:       "python_command_injection",
		severity: SeverityCritical,
		category: "injection",
		title:    "Command injection via subprocess with shell=True",
		message:  "subprocess.run/Popen/call with shell=True and user-controlled input allows command injection.",
		fix:      "Use subprocess with a string list and shell=False; validate arguments against an allowlist.",
		cwe:      "CWE-78",
		owasp:    "A03:2021",
	},
	{
		id:       "python_eval_injection",
		severity: SeverityCritical,
		category: "injection",
		title:    "Code injection via eval/exec",
		message:  "eval() or exec() with user-controllable input allows arbitrary code execution.",
		fix:      "Avoid eval/exec entirely; use ast.literal_eval for safe literal parsing or a dedicated parser.",
		cwe:      "CWE-94",
		owasp:    "A03:2021",
	},
	{
		id:       "python_pickle_deserialization",
		severity: SeverityHigh,
		category: "deserialization",
		title:    "Unsafe pickle deserialization",
		message:  "pickle.load/loads on untrusted data can execute arbitrary code (CWE-502).",
		fix:      "Never unpickle untrusted data; use JSON or a safe serialization format.",
		cwe:      "CWE-502",
		owasp:    "A08:2021",
	},
	{
		id:       "python_yaml_unsafe_load",
		severity: SeverityHigh,
		category: "deserialization",
		title:    "Unsafe YAML load without safe Loader",
		message:  "yaml.load without a safe Loader can execute arbitrary code.",
		fix:      "Use yaml.safe_load or yaml.load with Loader=yaml.SafeLoader.",
		cwe:      "CWE-502",
		owasp:    "A08:2021",
	},
	{
		id:       "python_sql_injection",
		severity: SeverityCritical,
		category: "injection",
		title:    "SQL injection via string interpolation",
		message:  "A SQL query is built with string interpolation (f-string or %-formatting), allowing SQL injection.",
		fix:      "Use parameterized queries (?, %s placeholders with a params tuple) instead of string interpolation.",
		cwe:      "CWE-89",
		owasp:    "A03:2021",
	},
	{
		id:       "python_hardcoded_secret",
		severity: SeverityCritical,
		category: "secrets",
		title:    "Hardcoded secret in source code",
		message:  "A secret-like variable (password, api_key, secret, token) is hardcoded in source code.",
		fix:      "Load secrets from environment variables, a secrets manager, or configuration files at runtime.",
		cwe:      "CWE-798",
		owasp:    "A07:2021",
	},
}

// Analyze parses Python source and reports findings.
func (p *PyASTAnalyzer) Analyze(ctx context.Context, in Input) ([]Finding, error) {
	if !looksLikePython(in) {
		return nil, nil
	}

	mod, err := parser2.ParseString(in.Filename, in.Code)
	if err != nil {
		// Unparsable Python — skip silently, external tools own this case.
		return nil, nil
	}

	lines := strings.Split(in.Code, "\n")
	filename := in.Filename
	if filename == "" {
		filename = "input.py"
	}

	visitor := &pyastVisitor{
		mod:         mod,
		lines:       lines,
		filename:    filename,
		findings:    nil,
		taintedVars: make(map[string]bool),
	}

	// Walk the AST
	for _, stmt := range mod.Body {
		visitor.visitStmt(stmt)
	}

	return visitor.findings, nil
}

type pyastVisitor struct {
	mod         *parser2.Module
	lines       []string
	filename    string
	findings    []Finding
	taintedVars map[string]bool // Tracks variables assigned from user input sources
}

func (v *pyastVisitor) visitStmt(stmt parser2.Stmt) {
	switch s := stmt.(type) {
	case *parser2.ExprStmt:
		v.visitExpr(s.Value)
	case *parser2.Assign:
		v.visitAssign(s)
	case *parser2.AnnAssign:
		// Annotated assignment: var: type = value
		if s.Value != nil {
			v.visitAssignSimple(s.Target, s.Value, s.P.Line)
			v.visitExpr(s.Value)
		}
		v.visitExpr(s.Target)
	case *parser2.AugAssign:
		v.visitExpr(s.Target)
		v.visitExpr(s.Value)
	case *parser2.Import:
		v.visitImport(s)
	case *parser2.ImportFrom:
		v.visitImportFrom(s)
	case *parser2.FunctionDef:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
	case *parser2.AsyncFunctionDef:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
	case *parser2.ClassDef:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
	case *parser2.If:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
		for _, stmt := range s.Orelse {
			v.visitStmt(stmt)
		}
	case *parser2.For:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
		for _, stmt := range s.Orelse {
			v.visitStmt(stmt)
		}
	case *parser2.While:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
		for _, stmt := range s.Orelse {
			v.visitStmt(stmt)
		}
	case *parser2.Try:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
		for _, handler := range s.Handlers {
			for _, stmt := range handler.Body {
				v.visitStmt(stmt)
			}
		}
		for _, stmt := range s.Orelse {
			v.visitStmt(stmt)
		}
		for _, stmt := range s.Finalbody {
			v.visitStmt(stmt)
		}
	case *parser2.With:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
	case *parser2.AsyncWith:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
	case *parser2.AsyncFor:
		for _, stmt := range s.Body {
			v.visitStmt(stmt)
		}
		for _, stmt := range s.Orelse {
			v.visitStmt(stmt)
		}
	case *parser2.Return:
		if s.Value != nil {
			v.visitExpr(s.Value)
		}
	case *parser2.Raise:
		if s.Exc != nil {
			v.visitExpr(s.Exc)
		}
	case *parser2.Assert:
		v.visitExpr(s.Test)
		if s.Msg != nil {
			v.visitExpr(s.Msg)
		}
	case *parser2.Delete:
		for _, target := range s.Targets {
			v.visitExpr(target)
		}
	case *parser2.TypeAlias:
		if s.Value != nil {
			v.visitExpr(s.Value)
		}
	case *parser2.Global, *parser2.Nonlocal, *parser2.Pass, *parser2.Break, *parser2.Continue:
		// No expressions to visit
	}
}

func (v *pyastVisitor) visitAssignSimple(target parser2.Expr, value parser2.Expr, line int) {
	if name, ok := target.(*parser2.Name); ok {
		if v.isSecretName(name.Id) {
			if v.isStringLiteral(value) {
				v.addFinding(line, "python_hardcoded_secret", &positionedNode{line: line})
			}
		}
	}
}

func (v *pyastVisitor) visitAssign(assign *parser2.Assign) {
	// Check for hardcoded secrets in assignments
	for _, target := range assign.Targets {
		if name, ok := target.(*parser2.Name); ok {
			if v.isSecretName(name.Id) {
				if v.isStringLiteral(assign.Value) {
					v.addFinding(assign.P.Line, "python_hardcoded_secret", assign)
				}
			}
			// Track tainted variables: if the value is a user input source, mark the target as tainted
			if v.isUserInputExpr(assign.Value) {
				v.taintedVars[name.Id] = true
			}
		}
		// Also check tuple/list targets
		if tuple, ok := target.(*parser2.Tuple); ok {
			for _, elt := range tuple.Elts {
				if name, ok := elt.(*parser2.Name); ok {
					if v.isSecretName(name.Id) {
						if v.isStringLiteral(assign.Value) {
							v.addFinding(assign.P.Line, "python_hardcoded_secret", assign)
						}
					}
					// Track tainted variables in tuple assignments
					if v.isUserInputExpr(assign.Value) {
						v.taintedVars[name.Id] = true
					}
				}
			}
		}
	}
	v.visitExpr(assign.Value)
	for _, target := range assign.Targets {
		v.visitExpr(target)
	}
}

func (v *pyastVisitor) visitImport(imp *parser2.Import) {
	for _, alias := range imp.Names {
		v.checkRiskyImport(alias.Name, imp.P.Line)
	}
}

func (v *pyastVisitor) visitImportFrom(imp *parser2.ImportFrom) {
	for _, alias := range imp.Names {
		fullName := imp.Module
		if fullName != "" {
			fullName += "."
		}
		fullName += alias.Name
		v.checkRiskyImport(fullName, imp.P.Line)
	}
}

func (v *pyastVisitor) checkRiskyImport(name string, line int) {
	lower := strings.ToLower(name)
	// Flag risky imports
	if lower == "pickle" || lower == "cpickle" ||
		lower == "yaml" || strings.HasPrefix(lower, "yaml.") {
		// We can't easily determine if safe_load is used from import alone,
		// but we can flag the import as risky context.
		// The actual yaml.load check happens in visitCall.
	}
}

func (v *pyastVisitor) visitExpr(expr parser2.Expr) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser2.Call:
		v.visitCall(e)
	case *parser2.Attribute:
		v.visitExpr(e.Value)
	case *parser2.Subscript:
		v.visitExpr(e.Value)
		if e.Slice != nil {
			v.visitExpr(e.Slice)
		}
	case *parser2.BinOp:
		v.visitExpr(e.Left)
		v.visitExpr(e.Right)
	case *parser2.BoolOp:
		for _, val := range e.Values {
			v.visitExpr(val)
		}
	case *parser2.UnaryOp:
		v.visitExpr(e.Operand)
	case *parser2.Compare:
		v.visitExpr(e.Left)
		for _, comp := range e.Comparators {
			v.visitExpr(comp)
		}
	case *parser2.Lambda:
		if e.Body != nil {
			v.visitExpr(e.Body)
		}
	case *parser2.IfExp:
		v.visitExpr(e.Test)
		v.visitExpr(e.Body)
		v.visitExpr(e.OrElse)
	case *parser2.List:
		for _, elt := range e.Elts {
			v.visitExpr(elt)
		}
	case *parser2.Tuple:
		for _, elt := range e.Elts {
			v.visitExpr(elt)
		}
	case *parser2.Dict:
		for _, key := range e.Keys {
			if key != nil {
				v.visitExpr(key)
			}
		}
		for _, val := range e.Values {
			v.visitExpr(val)
		}
	case *parser2.Set:
		for _, elt := range e.Elts {
			v.visitExpr(elt)
		}
	case *parser2.ListComp:
		v.visitExpr(e.Elt)
		for _, gen := range e.Gens {
			v.visitExpr(gen.Iter)
		}
	case *parser2.DictComp:
		v.visitExpr(e.Key)
		v.visitExpr(e.Value)
		for _, gen := range e.Gens {
			v.visitExpr(gen.Iter)
		}
	case *parser2.SetComp:
		v.visitExpr(e.Elt)
		for _, gen := range e.Gens {
			v.visitExpr(gen.Iter)
		}
	case *parser2.GeneratorExp:
		v.visitExpr(e.Elt)
		for _, gen := range e.Gens {
			v.visitExpr(gen.Iter)
		}
	case *parser2.JoinedStr:
		// f-string
		for _, part := range e.Values {
			if fv, ok := part.(*parser2.FormattedValue); ok {
				v.visitExpr(fv.Value)
			}
		}
	case *parser2.NamedExpr:
		v.visitExpr(e.Target)
		v.visitExpr(e.Value)
	case *parser2.Await:
		v.visitExpr(e.Value)
	case *parser2.Yield:
		if e.Value != nil {
			v.visitExpr(e.Value)
		}
	case *parser2.YieldFrom:
		v.visitExpr(e.Value)
	case *parser2.Starred:
		v.visitExpr(e.Value)
	case *parser2.Slice:
		if e.Lower != nil {
			v.visitExpr(e.Lower)
		}
		if e.Upper != nil {
			v.visitExpr(e.Upper)
		}
		if e.Step != nil {
			v.visitExpr(e.Step)
		}

	case *parser2.Constant, *parser2.Name, *parser2.FormattedValue,
		*parser2.TemplateStr, *parser2.Interpolation:
		// Leaf nodes - nothing to recurse
	}
}

func (v *pyastVisitor) visitCall(call *parser2.Call) {
	// Check for subprocess.run/Popen/call with shell=True
	if v.isSubprocessCall(call) {
		if v.hasShellTrue(call) {
			// Check if any argument is user-controlled OR if the command argument is not a pure string literal
			if v.hasUserInput(call) || v.hasNonLiteralCommandArg(call) {
				v.addFinding(call.P.Line, "python_command_injection", call)
			}
		}
	}

	// Check for eval/exec - inherently dangerous, always flag
	if v.isEvalExec(call) {
		v.addFinding(call.P.Line, "python_eval_injection", call)
	}

	// Check for pickle.load/loads - flag when argument is a variable reference (parameter or local var)
	if v.isPickleLoad(call) {
		if v.hasUserInput(call) || v.hasVariableArg(call) {
			v.addFinding(call.P.Line, "python_pickle_deserialization", call)
		}
	}

	// Check for yaml.load without safe Loader - flag when argument is a variable reference
	if v.isYamlLoad(call) {
		if !v.hasSafeYamlLoad(call) {
			if v.hasUserInput(call) || v.hasVariableArg(call) {
				v.addFinding(call.P.Line, "python_yaml_unsafe_load", call)
			}
		}
	}

	// Check for SQL injection via cursor.execute with string interpolation
	if v.isCursorExecute(call) {
		if v.hasStringInterpolation(call) {
			v.addFinding(call.P.Line, "python_sql_injection", call)
		}
	}

	// Recurse into arguments
	for _, arg := range call.Args {
		v.visitExpr(arg)
	}
	for _, kw := range call.Keywords {
		v.visitExpr(kw.Value)
	}
	v.visitExpr(call.Func)
}

func (v *pyastVisitor) addFinding(line int, ruleID string, node interface{}) {
	// Find the rule
	var rule *pyastRule
	for i := range pyastRules {
		if pyastRules[i].id == ruleID {
			rule = &pyastRules[i]
			break
		}
	}
	if rule == nil {
		return
	}

	snippet := ""
	if line > 0 && line <= len(v.lines) {
		snippet = strings.TrimSpace(v.lines[line-1])
	}

	// Compute base confidence from severity
	baseConf := baseConfidence(rule.severity)

	// Apply calibration
	confidence := CalibrateConfidence(rule.id, baseConf)

	v.findings = append(v.findings, Finding{
		RuleID:      rule.id,
		Analyzers:   []string{"pyast"},
		Severity:    rule.severity,
		Category:    rule.category,
		Title:       rule.title,
		Message:     rule.message,
		Filename:    v.filename,
		Line:        line,
		Snippet:     snippet,
		Fix:         rule.fix,
		CWE:         rule.cwe,
		OWASP:       rule.owasp,
		Confidence:  confidence,
		Fingerprint: ComputeFingerprint(v.filename, line, snippet, rule.id),
		RuleAliases: v.getRuleAliases(rule.id),
	})
}

func (v *pyastVisitor) getRuleAliases(ruleID string) []string {
	// Map pyast rules to existing builtin rule IDs for cross-analyzer correlation
	aliases := map[string][]string{
		"python_command_injection":      {"python_command_injection"},
		"python_eval_injection":         {"python_eval_exec"},
		"python_pickle_deserialization": {"python_pickle_load"},
		"python_yaml_unsafe_load":       {"python_unsafe_yaml"},
		"python_sql_injection":          {"python_sql_injection_fstring", "python_sql_injection_format", "sql_injection"},
		"python_hardcoded_secret":       {"hardcoded_password"},
	}
	return aliases[ruleID]
}

// --- Helper functions ---

func (v *pyastVisitor) isSubprocessCall(call *parser2.Call) bool {
	funcName := v.getFuncName(call.Func)
	return funcName == "subprocess.run" || funcName == "subprocess.Popen" ||
		funcName == "subprocess.call" || funcName == "subprocess.check_call" ||
		funcName == "subprocess.check_output"
}

func (v *pyastVisitor) hasShellTrue(call *parser2.Call) bool {
	for _, kw := range call.Keywords {
		if kw.Arg == "shell" {
			if constVal, ok := kw.Value.(*parser2.Constant); ok {
				// Boolean constants have Value=nil and Kind="True"/"False"
				if constVal.Kind == "True" || constVal.Kind == "true" || constVal.Value == true {
					return true
				}
			}
		}
	}
	return false
}

func (v *pyastVisitor) isEvalExec(call *parser2.Call) bool {
	funcName := v.getFuncName(call.Func)
	return funcName == "eval" || funcName == "exec"
}

func (v *pyastVisitor) isPickleLoad(call *parser2.Call) bool {
	funcName := v.getFuncName(call.Func)
	lower := strings.ToLower(funcName)
	return lower == "pickle.loads" || lower == "pickle.load" ||
		lower == "cpickle.loads" || lower == "cpickle.load"
}

func (v *pyastVisitor) isYamlLoad(call *parser2.Call) bool {
	funcName := v.getFuncName(call.Func)
	return funcName == "yaml.load"
}

func (v *pyastVisitor) hasSafeYamlLoad(call *parser2.Call) bool {
	// Check if Loader=yaml.SafeLoader is passed
	for _, kw := range call.Keywords {
		if kw.Arg == "Loader" {
			// Check if it's yaml.SafeLoader
			if attr, ok := kw.Value.(*parser2.Attribute); ok {
				if name, ok := attr.Value.(*parser2.Name); ok && name.Id == "yaml" {
					if attr.Attr == "SafeLoader" {
						return true
					}
				}
			}
		}
	}
	return false
}

// hasVariableArg checks if any argument is a variable reference (Name node)
// This catches function parameters and local variables passed to dangerous functions
func (v *pyastVisitor) hasVariableArg(call *parser2.Call) bool {
	for _, arg := range call.Args {
		if v.isVariableRef(arg) {
			return true
		}
	}
	for _, kw := range call.Keywords {
		if v.isVariableRef(kw.Value) {
			return true
		}
	}
	return false
}

func (v *pyastVisitor) isVariableRef(expr parser2.Expr) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *parser2.Name:
		// Variable reference - could be a parameter or local variable
		return true
	case *parser2.BinOp:
		// Check both sides for variable references
		return v.isVariableRef(e.Left) || v.isVariableRef(e.Right)
	case *parser2.Call:
		// Function call result - could be user input
		return v.hasUserInput(e) || v.hasVariableArg(e)
	case *parser2.Subscript:
		// Subscript access like sys.argv[1]
		return v.isVariableRef(e.Value)
	case *parser2.Attribute:
		// Attribute access like request.args
		return v.isVariableRef(e.Value)
	case *parser2.JoinedStr:
		// f-string with formatted values
		for _, part := range e.Values {
			if fv, ok := part.(*parser2.FormattedValue); ok {
				if v.isVariableRef(fv.Value) {
					return true
				}
			}
		}
	}
	return false
}

// hasNonLiteralCommandArg checks if the first argument (command) to subprocess
// is not a pure string literal (e.g., contains variables, concatenation, etc.)
func (v *pyastVisitor) hasNonLiteralCommandArg(call *parser2.Call) bool {
	if len(call.Args) == 0 {
		return false
	}
	arg := call.Args[0]
	// If it's not a pure string constant, it's potentially dangerous
	return !v.isStringConstant(arg)
}

func (v *pyastVisitor) isCursorExecute(call *parser2.Call) bool {
	funcName := v.getFuncName(call.Func)
	return funcName == "cursor.execute" || funcName == "cursor.executemany"
}

func (v *pyastVisitor) hasStringInterpolation(call *parser2.Call) bool {
	// Check first argument (the query string)
	if len(call.Args) > 0 {
		arg := call.Args[0]
		// Check for JoinedStr (f-string)
		if _, ok := arg.(*parser2.JoinedStr); ok {
			return true
		}
		// Check for BinOp with Mod (%-formatting) or Add (+ concatenation)
		if binOp, ok := arg.(*parser2.BinOp); ok {
			// Check if the left side is a string constant (SQL string)
			if v.isStringConstant(binOp.Left) {
				return true
			}
			// Also check right side for SQL string concatenation
			if v.isStringConstant(binOp.Right) {
				return true
			}
		}
	}
	return false
}

func (v *pyastVisitor) isStringConstant(expr parser2.Expr) bool {
	switch e := expr.(type) {
	case *parser2.Constant:
		return e.Kind == "str" || e.Kind == "bytes"
	case *parser2.JoinedStr:
		return true
	}
	return false
}

func (v *pyastVisitor) isSecretName(name string) bool {
	lower := strings.ToLower(name)
	secretNames := []string{"password", "passwd", "secret", "api_key", "apikey", "api_secret",
		"private_key", "access_token", "auth_token", "jwt_secret", "db_password"}
	for _, s := range secretNames {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

func (v *pyastVisitor) isStringLiteral(expr parser2.Expr) bool {
	switch e := expr.(type) {
	case *parser2.Constant:
		return e.Kind == "str" || e.Kind == "bytes"
	}
	return false
}

func (v *pyastVisitor) hasUserInput(call *parser2.Call) bool {
	// Check all arguments and keywords for user input patterns
	for _, arg := range call.Args {
		if v.isUserInputExpr(arg) {
			return true
		}
	}
	for _, kw := range call.Keywords {
		if v.isUserInputExpr(kw.Value) {
			return true
		}
	}
	return false
}

func (v *pyastVisitor) isUserInputExpr(expr parser2.Expr) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *parser2.Call:
		funcName := v.getFuncName(e.Func)
		// Common user input sources
		if funcName == "input" ||
			funcName == "sys.argv" ||
			funcName == "os.getenv" ||
			funcName == "request.args.get" ||
			funcName == "request.form.get" ||
			funcName == "request.get_json" ||
			funcName == "request.json" ||
			funcName == "os.environ" {
			return true
		}
		// Recurse into call arguments
		for _, arg := range e.Args {
			if v.isUserInputExpr(arg) {
				return true
			}
		}
		for _, kw := range e.Keywords {
			if v.isUserInputExpr(kw.Value) {
				return true
			}
		}
	case *parser2.Attribute:
		// Check for request.args, request.form, request.json, os.environ
		if name, ok := e.Value.(*parser2.Name); ok {
			if name.Id == "request" || name.Id == "os" {
				return true
			}
		}
		v.visitExpr(e.Value)
	case *parser2.Subscript:
		// Check for request.args["key"], request.form["key"]
		if attr, ok := e.Value.(*parser2.Attribute); ok {
			if name, ok := attr.Value.(*parser2.Name); ok && name.Id == "request" {
				return true
			}
		}
		// Also check for os.environ["key"]
		if attr, ok := e.Value.(*parser2.Attribute); ok {
			if name, ok := attr.Value.(*parser2.Name); ok && name.Id == "os" && attr.Attr == "environ" {
				return true
			}
		}
		// Check for sys.argv[index]
		if attr, ok := e.Value.(*parser2.Attribute); ok {
			if name, ok := attr.Value.(*parser2.Name); ok && name.Id == "sys" && attr.Attr == "argv" {
				return true
			}
		}
	case *parser2.Name:
		// Check for sys.argv
		if e.Id == "argv" {
			return true
		}
		// Check if this variable is tracked as tainted
		if v.taintedVars[e.Id] {
			return true
		}
	case *parser2.BinOp:
		// Check both sides of binary operations (e.g., string concatenation)
		return v.isUserInputExpr(e.Left) || v.isUserInputExpr(e.Right)
	case *parser2.JoinedStr:
		// f-strings - check the formatted values
		for _, part := range e.Values {
			if fv, ok := part.(*parser2.FormattedValue); ok {
				if v.isUserInputExpr(fv.Value) {
					return true
				}
			}
		}
	}
	return false
}

func (v *pyastVisitor) getFuncName(expr parser2.Expr) string {
	switch e := expr.(type) {
	case *parser2.Name:
		return e.Id
	case *parser2.Attribute:
		parts := []string{}
		cur := e
		for {
			parts = append([]string{cur.Attr}, parts...)
			if name, ok := cur.Value.(*parser2.Name); ok {
				parts = append([]string{name.Id}, parts...)
				break
			}
			if attr, ok := cur.Value.(*parser2.Attribute); ok {
				cur = attr
				continue
			}
			break
		}
		return strings.Join(parts, ".")
	}
	return ""
}

// positionedNode is a helper for nodes that only have a line number
type positionedNode struct {
	line int
}

func (n *positionedNode) Pos() parser2.Pos {
	return parser2.Pos{Line: n.line, Col: 0}
}
