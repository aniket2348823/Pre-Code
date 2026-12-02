package scanner

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

// GoASTAnalyzer finds Go defects that regex rules cannot distinguish because
// they require data-flow context: whether a query/command/URL argument is
// tainted user input, and whether a *sql.Rows handle is closed.
type GoASTAnalyzer struct{}

// NewGoASTAnalyzer returns the Go AST analyzer. It is always available; it
// self-skips non-Go or unparsable input.
func NewGoASTAnalyzer() Analyzer { return &GoASTAnalyzer{} }

func (g *GoASTAnalyzer) Name() string    { return "goast" }
func (g *GoASTAnalyzer) Available() bool { return true }

// goastTaintedIdents are identifiers treated as untrusted input sources.
// "query" intentionally omitted: commonly used for both constant SQL strings
// and dynamic queries; rely on taint tracking from actual sources instead.
var goastTaintedIdents = map[string]bool{
	"req":       true,
	"params":    true,
	"input":     true,
	"userInput": true,
}

// goastFuncSummary tracks taint flow for a function: which params are tainted
// and whether the return value is tainted. Used for intra-package taint propagation.
type goastFuncSummary struct {
	taintedParams map[int]bool // param index -> tainted
	returnTainted bool
}

// goastPackageSummaries caches function summaries per package/file
var goastPackageSummaries = map[string]map[string]goastFuncSummary{}

// goastCurrentFile tracks the file being analyzed for intra-package calls
var goastCurrentFile string

// goastTaintedSelectors are selector-expression prefixes treated as untrusted.
var goastTaintedSelectors = []string{
	"req.",
	"r.Form",
	"r.URL",
	"r.Body",
}

// Analyze parses Go source and reports taint-style and resource-leak findings.
// Non-Go input and unparsable Go return no findings and no error — external
// tools own that case.
func (g *GoASTAnalyzer) Analyze(ctx context.Context, in Input) ([]Finding, error) {
	if !looksLikeGo(in) {
		return nil, nil
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, in.Filename, in.Code, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil
	}

	filename := in.Filename
	if filename == "" {
		filename = "input.go"
	}
	lines := strings.Split(in.Code, "\n")

	// Reset per-file state
	goastCurrentFile = filename
	goastPackageSummaries[filename] = make(map[string]goastFuncSummary)

	// First pass: build function summaries for intra-package taint tracking
	buildFuncSummaries(file, fset, lines, filename)

	var out []Finding

	// Per-function analysis: variable taint tracking + rows not closed + sink detection
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncDecl:
			if node.Body == nil {
				return true
			}
			varTaint := make(map[string]bool)
			// Inspect function body for variable taint propagation
			ast.Inspect(node.Body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.AssignStmt:
					// Check if RHS is a tainted call
					for i, rhs := range stmt.Rhs {
						if call, ok := rhs.(*ast.CallExpr); ok {
							if isTaintedCall(call, varTaint) {
								// Mark LHS variables as tainted
								if i < len(stmt.Lhs) {
									if ident, ok := stmt.Lhs[i].(*ast.Ident); ok {
										varTaint[ident.Name] = true
									}
								}
							}
						}
					}
				}
				return true
			})
			// Check for sink calls with tainted variables
			ast.Inspect(node.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					out = append(out, goastCallFindingsWithTaint(call, fset, lines, filename, varTaint)...)
				}
				return true
			})
			// Check for rows not closed
			out = append(out, goastRowsFindings(node.Body, fset, lines, filename)...)
		case *ast.FuncLit:
			if node.Body == nil {
				return true
			}
			varTaint := make(map[string]bool)
			ast.Inspect(node.Body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.AssignStmt:
					for i, rhs := range stmt.Rhs {
						if call, ok := rhs.(*ast.CallExpr); ok {
							if isTaintedCall(call, varTaint) {
								if i < len(stmt.Lhs) {
									if ident, ok := stmt.Lhs[i].(*ast.Ident); ok {
										varTaint[ident.Name] = true
									}
								}
							}
						}
					}
				}
				return true
			})
			ast.Inspect(node.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					out = append(out, goastCallFindingsWithTaint(call, fset, lines, filename, varTaint)...)
				}
				return true
			})
			out = append(out, goastRowsFindings(node.Body, fset, lines, filename)...)
		}
		return true
	})
	return out, nil
}

// isTaintedCall checks if a call expression returns tainted data.
func isTaintedCall(call *ast.CallExpr, varTaint map[string]bool) bool {
	fnName := getFuncName(call)
	if fnName == "" {
		return false
	}
	summary, ok := goastPackageSummaries[goastCurrentFile][fnName]
	if !ok || !summary.returnTainted {
		return false
	}
	// Check if any argument is tainted (either from varTaint or tainted idents)
	for i, arg := range call.Args {
		if summary.taintedParams[i] && isTaintedExprWithContext(arg, nil, varTaint) {
			return true
		}
	}
	// Also check if function returns tainted and any arg is tainted
	if summary.returnTainted {
		for _, arg := range call.Args {
			if isTaintedExprWithContext(arg, nil, varTaint) {
				return true
			}
		}
	}
	return false
}

// goastCallFindingsWithTaint inspects a call expression with variable taint context.
func goastCallFindingsWithTaint(call *ast.CallExpr, fset *token.FileSet, lines []string, filename string, varTaint map[string]bool) []Finding {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}

	var findings []Finding
	line := fset.Position(call.Pos()).Line

	// Check if first argument is a tainted expression (not just ident)
	if len(call.Args) > 0 {
		arg := call.Args[0]
		// Check if the argument expression is tainted (handles idents, binary expr, calls, etc.)
		if isTaintedExprWithContext(arg, nil, varTaint) {
			// Tainted expression passed to sink - check sink types
			switch {
			case (pkg.Name == "db" || pkg.Name == "sql" || pkg.Name == "database") &&
				(sel.Sel.Name == "Query" || sel.Sel.Name == "QueryContext" || sel.Sel.Name == "QueryRow"):
				if !isParameterizedQuery(call.Args[0], call.Args[1:]) {
					findings = append(findings, goastFinding(goastRuleQueryRowTainted, line, lines, filename))
				}
			case (pkg.Name == "db" || pkg.Name == "sql" || pkg.Name == "database") &&
				(sel.Sel.Name == "Exec" || sel.Sel.Name == "ExecContext"):
				if !isParameterizedQuery(call.Args[0], call.Args[1:]) {
					findings = append(findings, goastFinding(goastRuleExecTainted, line, lines, filename))
				}
			}
		}
	}

	// Also check other sink types (fmt.Sprintf, exec.Command, http.Get, etc.)
	findings = append(findings, goastCallFindings(call, fset, lines, filename)...)
	return findings
}

// looksLikeGo reports whether the input is plausibly Go source.
func looksLikeGo(in Input) bool {
	if in.Language != "" && !strings.EqualFold(in.Language, "go") {
		return false
	}
	if in.Filename != "" && in.Language == "" {
		return strings.HasSuffix(strings.ToLower(in.Filename), ".go")
	}
	return true
}

// goastRowsFindings reports *sql.Rows values assigned from Query/QueryContext/QueryRow
// that are never closed on all paths in the enclosing function.
// Uses CFG-like analysis: tracks Close calls in each branch of if statements
// containing the Query/QueryRow/Exec.
func goastRowsFindings(body *ast.BlockStmt, fset *token.FileSet, lines []string, filename string) []Finding {
	if body == nil {
		return nil
	}

	type rowsUse struct {
		name string
		line int
		// Track which if-statement scope this rows was opened in
		scopeDepth int
	}
	var opened []rowsUse
	// closed tracks rows closed unconditionally (defer or top-level)
	closed := map[string]bool{}
	// conditionalClose tracks rows closed within if branches
	// map[rowsName]map[scopeDepth]bool -> closed in this scope
	conditionalClose := map[string]map[int]bool{}

	// Track current scope depth for if statements
	scopeDepth := 0

	var walk func(ast.Node)
	walk = func(n ast.Node) {
		switch node := n.(type) {
		case *ast.BlockStmt:
			for _, stmt := range node.List {
				walk(stmt)
			}
		case *ast.AssignStmt:
			if len(node.Lhs) < 2 {
				return
			}
			name, ok := node.Lhs[0].(*ast.Ident)
			if !ok || name.Name == "_" {
				return
			}
			call, ok := node.Rhs[0].(*ast.CallExpr)
			if !ok || !isQueryCall(call) {
				return
			}
			opened = append(opened, rowsUse{name: name.Name, line: fset.Position(node.Pos()).Line, scopeDepth: scopeDepth})
		case *ast.DeferStmt:
			if name, ok := closeReceiver(node.Call); ok {
				closed[name] = true
			}
		case *ast.CallExpr:
			if name, ok := closeReceiver(node); ok {
				if scopeDepth == 0 {
					closed[name] = true
				} else {
					if conditionalClose[name] == nil {
						conditionalClose[name] = make(map[int]bool)
					}
					conditionalClose[name][scopeDepth] = true
				}
			}
		case *ast.IfStmt:
			scopeDepth++
			walk(node.Init)
			walk(node.Cond)
			walk(node.Body)
			if node.Else != nil {
				walk(node.Else)
			}
			scopeDepth--
		case *ast.ForStmt:
			walk(node.Init)
			walk(node.Cond)
			walk(node.Post)
			walk(node.Body)
		case *ast.RangeStmt:
			walk(node.X)
			walk(node.Body)
		case *ast.SwitchStmt:
			walk(node.Init)
			walk(node.Tag)
			walk(node.Body)
		case *ast.TypeSwitchStmt:
			walk(node.Init)
			walk(node.Assign)
			walk(node.Body)
		case *ast.SelectStmt:
			walk(node.Body)
		case *ast.ReturnStmt:
			// Return statement - nothing special needed
		case *ast.LabeledStmt:
			walk(node.Stmt)
		case *ast.ExprStmt:
			walk(node.X)
		case *ast.IncDecStmt:
		case *ast.GoStmt:
		case *ast.SendStmt:
		}
	}

	walk(body)

	// Check each opened rows
	var out []Finding
	for _, r := range opened {
		// If closed unconditionally (defer or top-level), it's safe
		if closed[r.name] {
			continue
		}

		// Check if closed in all branches at the scope where it was opened
		closesInScope := conditionalClose[r.name]
		if len(closesInScope) == 0 {
			// No conditional closes at all
			out = append(out, goastFinding(goastRuleRowsNotClosed, r.line, lines, filename))
			continue
		}

		// Check if there's a close at the same scope depth or higher (parent scope)
		foundClose := false
		for depth, closedAtDepth := range closesInScope {
			if closedAtDepth && depth <= r.scopeDepth {
				foundClose = true
				break
			}
		}
		if !foundClose {
			out = append(out, goastFinding(goastRuleRowsNotClosed, r.line, lines, filename))
		}
	}
	return out
}

// closeReceiver returns the receiver name for `<name>.Close()` calls.
func closeReceiver(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Close" {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

// goastSQLFormat reports whether expr is a string literal containing a SQL
// statement keyword.
func goastSQLFormat(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	upper := strings.ToUpper(lit.Value)
	for _, kw := range []string{"SELECT ", "INSERT ", "UPDATE ", "DELETE ", "DROP ", "EXEC "} {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	return false
}

// goastSelectorString flattens a selector chain (a.b.c) into a dotted string.
func goastSelectorString(sel *ast.SelectorExpr) string {
	var parts []string
	var walk func(ast.Expr) bool
	walk = func(e ast.Expr) bool {
		switch v := e.(type) {
		case *ast.Ident:
			parts = append(parts, v.Name)
			return true
		case *ast.SelectorExpr:
			if !walk(v.X) {
				return false
			}
			parts = append(parts, v.Sel.Name)
			return true
		case *ast.CallExpr:
			return walk(v.Fun)
		}
		return false
	}
	if !walk(sel) {
		return ""
	}
	return strings.Join(parts, ".")
}

// goastRule describes one AST rule's static metadata.
type goastRule struct {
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
	goastRuleSQLSprintf = goastRule{
		id:       "goast_sql_sprintf",
		severity: SeverityCritical,
		category: "injection",
		title:    "SQL query built with tainted fmt.Sprintf",
		message:  "A SQL statement is built with fmt.Sprintf from user-controlled input; string interpolation bypasses parameterization.",
		fix:      "Use parameterized queries ($1, $2) and pass user input as arguments, never interpolated into SQL.",
		cwe:      "CWE-89",
		owasp:    "A03:2021",
	}
	goastRuleExecTainted = goastRule{
		id:       "goast_exec_tainted",
		severity: SeverityCritical,
		category: "injection",
		title:    "Command executed with tainted argument",
		message:  "exec.Command receives a user-controlled argument, allowing command injection.",
		fix:      "Pass a fixed command with an allowlist of arguments; never pass request input to exec.Command.",
		cwe:      "CWE-78",
		owasp:    "A03:2021",
	}
	goastRuleRowsNotClosed = goastRule{
		id:       "goast_rows_not_closed",
		severity: SeverityHigh,
		category: "quality",
		title:    "sql.Rows never closed",
		message:  "A *sql.Rows value returned by Query is not closed, leaking a database connection.",
		fix:      "Add `defer rows.Close()` immediately after the error check.",
		cwe:      "CWE-772",
		owasp:    "A04:2021",
	}
	goastRuleSSRFTainted = goastRule{
		id:       "goast_ssrf_tainted",
		severity: SeverityHigh,
		category: "ssrf",
		title:    "SSRF via tainted URL",
		message:  "An HTTP request is made to a URL derived from user-controlled input.",
		fix:      "Validate the URL scheme and host against an allowlist; block internal and private address ranges.",
		cwe:      "CWE-918",
		owasp:    "A10:2021",
	}
	goastRuleQueryRowTainted = goastRule{
		id:       "goast_queryrow_tainted",
		severity: SeverityCritical,
		category: "injection",
		title:    "QueryRow with tainted query",
		message:  "A SQL QueryRow is executed with a query built from user-controlled input, allowing SQL injection.",
		fix:      "Use parameterized queries with placeholders ($1, $2) and pass user input as separate arguments.",
		cwe:      "CWE-89",
		owasp:    "A03:2021",
	}
)

// buildFuncSummaries analyzes all function declarations in a file to build
// taint summaries for intra-package taint propagation.
func buildFuncSummaries(file *ast.File, fset *token.FileSet, lines []string, filename string) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		summary := analyzeFuncTaint(fn, fset, lines, filename)
		goastPackageSummaries[filename][fn.Name.Name] = summary
	}
}

// analyzeFuncTaint analyzes a function body to determine which parameters
// are tainted and whether the return value is tainted.
func analyzeFuncTaint(fn *ast.FuncDecl, fset *token.FileSet, lines []string, filename string) goastFuncSummary {
	summary := goastFuncSummary{
		taintedParams: make(map[int]bool),
		returnTainted: false,
	}

	if fn.Type.Params == nil {
		return summary
	}

	// Track which parameters are tainted based on their usage
	paramNames := make(map[string]int)
	for i, param := range fn.Type.Params.List {
		for _, name := range param.Names {
			paramNames[name.Name] = i
		}
	}

	// Check if any return statement returns a tainted expression
	// Also track which parameters are used in tainted expressions
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ReturnStmt:
			for _, result := range node.Results {
				if isTaintedExprWithContext(result, nil, nil) {
					summary.returnTainted = true
					// Also mark any parameter identifiers in the result as tainted
					ast.Inspect(result, func(n ast.Node) bool {
						if ident, ok := n.(*ast.Ident); ok {
							if paramIdx, ok := paramNames[ident.Name]; ok {
								summary.taintedParams[paramIdx] = true
							}
						}
						return true
					})
				}
			}
		case *ast.AssignStmt:
			// Track if a parameter is reassigned from a tainted source
			for i, lhs := range node.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					if paramIdx, ok := paramNames[ident.Name]; ok && i < len(node.Rhs) {
						if isTaintedExprWithContext(node.Rhs[i], nil, nil) {
							summary.taintedParams[paramIdx] = true
						}
					}
				}
			}
		case *ast.CallExpr:
			// Check if any argument is a parameter used in a sink context
			// This helps identify parameters that are taint sources
			for _, arg := range node.Args {
				if isTaintedExprWithContext(arg, nil, nil) {
					// Walk the arg to find parameter identifiers
					ast.Inspect(arg, func(n ast.Node) bool {
						if ident, ok := n.(*ast.Ident); ok {
							if paramIdx, ok := paramNames[ident.Name]; ok {
								summary.taintedParams[paramIdx] = true
							}
						}
						return true
					})
				}
			}
		}
		return true
	})

	return summary
}

// isTaintedExpr reports whether an expression derives from a user-input source.
func isTaintedExpr(expr ast.Expr) bool {
	return isTaintedExprWithContext(expr, nil, nil)
}

// isTaintedExprWithContext reports whether an expression is tainted, with
// optional context for intra-package function call tracking and variable taint map.
func isTaintedExprWithContext(expr ast.Expr, visited map[string]bool, varTaint map[string]bool) bool {
	if visited == nil {
		visited = make(map[string]bool)
	}

	switch e := expr.(type) {
	case *ast.Ident:
		// Check if it's a known tainted identifier
		if goastTaintedIdents[e.Name] {
			return true
		}
		// Check if it's a variable marked as tainted in current function
		if varTaint != nil && varTaint[e.Name] {
			return true
		}
		// Check if it's a constant string literal (not tainted)
		if isConstStringLiteral(e) {
			return false
		}
		return false
	case *ast.SelectorExpr:
		if isTaintedExprWithContext(e.X, visited, varTaint) {
			return true
		}
		name := goastSelectorString(e)
		for _, prefix := range goastTaintedSelectors {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		// Check for intra-package function calls that propagate taint
		if fnName := getFuncName(e); fnName != "" {
			if summary, ok := goastPackageSummaries[goastCurrentFile][fnName]; ok && !visited[fnName] {
				visited[fnName] = true
				// If any tainted argument is passed to a tainted parameter, the call is tainted
				for i, arg := range e.Args {
					if summary.taintedParams[i] && isTaintedExprWithContext(arg, visited, varTaint) {
						return true
					}
				}
				// If the function returns tainted and any arg is tainted, propagate
				if summary.returnTainted {
					for _, arg := range e.Args {
						if isTaintedExprWithContext(arg, visited, varTaint) {
							return true
						}
					}
				}
			}
		}
		if isTaintedExprWithContext(e.Fun, visited, varTaint) {
			return true
		}
		for _, arg := range e.Args {
			if isTaintedExprWithContext(arg, visited, varTaint) {
				return true
			}
		}
		return false
	case *ast.BinaryExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint) || isTaintedExprWithContext(e.Y, visited, varTaint)
	case *ast.ParenExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint)
	case *ast.IndexExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint)
	case *ast.StarExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint)
	case *ast.UnaryExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint)
	case *ast.SliceExpr:
		return isTaintedExprWithContext(e.X, visited, varTaint)
	case *ast.KeyValueExpr:
		return isTaintedExprWithContext(e.Value, visited, varTaint)
	}
	return false
}

// isConstStringLiteral checks if an identifier refers to a constant string literal.
// This helps reduce false positives where a variable named "query" or "input"
// actually holds a constant string.
func isConstStringLiteral(ident *ast.Ident) bool {
	// We can't easily track constant definitions across the AST without
	// more complex analysis. For now, we check if the name suggests it's
	// a constant (all caps or starts with lowercase but is not in tainted list).
	// The main check happens in goastCallFindings where we check the actual
	// expression being passed.
	return false
}

// getFuncName extracts the function name from a call expression if it's a simple identifier.
func getFuncName(call *ast.CallExpr) string {
	if ident, ok := call.Fun.(*ast.Ident); ok {
		return ident.Name
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		// For method calls like db.Query(), return the method name
		return sel.Sel.Name
	}
	return ""
}

// isQueryCall reports whether call is db.Query(...) / db.QueryContext(...) / db.QueryRow(...).
func isQueryCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "Query" || sel.Sel.Name == "QueryContext" || sel.Sel.Name == "QueryRow"
}

// isExecCall reports whether call is db.Exec(...) / db.ExecContext(...).
func isExecCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "Exec" || sel.Sel.Name == "ExecContext"
}

// goastCallFindings inspects one call expression for the tainted-sink rules.
func goastCallFindings(call *ast.CallExpr, fset *token.FileSet, lines []string, filename string) []Finding {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}

	var findings []Finding
	line := fset.Position(call.Pos()).Line

	switch {
	case pkg.Name == "fmt" && sel.Sel.Name == "Sprintf":
		if len(call.Args) < 2 || !goastSQLFormat(call.Args[0]) {
			return nil
		}
		for _, arg := range call.Args[1:] {
			if isTaintedExpr(arg) {
				findings = append(findings, goastFinding(goastRuleSQLSprintf, line, lines, filename))
				break
			}
		}

	case pkg.Name == "exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext"):
		for _, arg := range call.Args {
			if isTaintedExpr(arg) {
				findings = append(findings, goastFinding(goastRuleExecTainted, line, lines, filename))
				break
			}
		}

	case pkg.Name == "http" && (sel.Sel.Name == "Get" || sel.Sel.Name == "Post" || sel.Sel.Name == "Head"):
		if len(call.Args) > 0 && isTaintedExpr(call.Args[0]) {
			findings = append(findings, goastFinding(goastRuleSSRFTainted, line, lines, filename))
		}

	// SQL injection via Query/QueryContext/QueryRow/Exec/ExecContext with tainted query
	case (pkg.Name == "db" || pkg.Name == "sql" || pkg.Name == "database") &&
		(sel.Sel.Name == "Query" || sel.Sel.Name == "QueryContext" || sel.Sel.Name == "QueryRow" ||
			sel.Sel.Name == "Exec" || sel.Sel.Name == "ExecContext"):
		if len(call.Args) > 0 && isTaintedExpr(call.Args[0]) {
			// Check if it's a parameterized query (safe)
			if isParameterizedQuery(call.Args[0], call.Args[1:]) {
				return nil
			}
			rule := goastRuleQueryRowTainted
			if sel.Sel.Name == "Exec" || sel.Sel.Name == "ExecContext" {
				rule = goastRuleExecTainted // Reuse existing rule for Exec
			}
			findings = append(findings, goastFinding(rule, line, lines, filename))
		}
	}
	return findings
}

// isParameterizedQuery checks if the query string is a constant with placeholders
// and the arguments are passed separately (not concatenated).
func isParameterizedQuery(queryExpr ast.Expr, args []ast.Expr) bool {
	// Check if query is a string literal with placeholders ($1, ?, etc.)
	lit, ok := queryExpr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	queryStr := lit.Value
	// Check for common placeholder patterns
	hasPlaceholder := strings.Contains(queryStr, "$1") || strings.Contains(queryStr, "?")
	if !hasPlaceholder {
		return false
	}
	// If there are placeholders and args are provided, it's parameterized
	return len(args) > 0
}

// goastFinding builds a finding for one rule at a source line.
func goastFinding(rule goastRule, line int, lines []string, filename string) Finding {
	snippet := ""
	if line > 0 && line <= len(lines) {
		snippet = strings.TrimSpace(lines[line-1])
	}
	return Finding{
		RuleID:      rule.id,
		Analyzers:   []string{"goast"},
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
