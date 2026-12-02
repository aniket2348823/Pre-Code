# Accuracy Expansion Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Raise the measured accuracy of both analysis engines — deterministic static analysis and the LLM reviewer — and prove it with a labeled evaluation harness, without changing the public API or the existing architecture.

**Architecture:** The deterministic engine stays a set of `Analyzer` implementations reconciled by `scanner.Engine`. Accuracy comes from four additions: AST-based analyzers for Go (fewer regex false positives), finding clustering that collapses overlapping rules on one line, per-rule confidence calibration learned from a labeled corpus, and broader language/config coverage. The LLM engine stays inside `proxy.DualEngineAnalyzer`; accuracy comes from a stricter prompt contract, schema-validated parsing, and a grounding check that drops findings whose reported line/snippet does not exist in the scanned code. A new `internal/eval` package measures precision/recall/F1 on a labeled corpus so every claim is a number, not an opinion.

**Tech Stack:** Go 1.26 (stdlib `go/ast`, `go/parser`), existing scanner/proxy/confidence packages, PostgreSQL 16 + pgvector via Docker for live migration verification.

**Spec:** `docs/superpowers/plans/2026-12-02-accuracy-expansion.md` (this document; the design decisions live in the "Decisions" section below).

---

## Global Constraints

- Do not change public HTTP routes, request/response JSON field names, or MCP tool names.
- Do not add a new LLM provider abstraction; extend the existing `llm.ModelRouter` and `proxy.DualEngineAnalyzer`.
- Every new analyzer must self-skip (not error) when its tool/runtime is unavailable.
- Every detection change needs both a positive test (must fire) and a negative test (must not fire on the safe look-alike).
- No hardcoded credentials in source or tests. Live LLM eval reads `$env:FREELLMAPI_KEY`.
- Tests must pass with `go test -short -count=1 ./...`; no test may require Postgres/Redis/NATS unless it checks `testing.Short()` and skips.
- Do not `git add -A` or commit unrelated working-tree changes; the tree already contains ~74 uncommitted files from prior work.
- Report `VERIFIED` only with a command and its exit code; otherwise `NOT VERIFIED` / `BLOCKED`.

## Review Focus

1. **Safe look-alikes** — code that contains a dangerous-looking token but is safe (parameterized query, test fixture, documentation string). Every new rule must have a negative test.
2. **Hallucinated LLM line numbers** — the model reports a line that does not exist or a snippet that is not on that line. Grounding must drop it, not score it.
3. **Overlapping rules** — one real defect matched by three regexes must produce one finding, not three.
4. **Confidence inversion** — a critical finding must never yield a higher grade than a clean scan of the same file.
5. **Degraded engine paths** — when the LLM times out or returns junk, the result must be `Degraded=true`, never a clean pass.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/scanner/builtin.go` | Existing regex rules; add metadata fields, do not delete rules |
| `internal/scanner/goast.go` *(new)* | Go AST analyzer: taint-ish source→sink checks, resource leaks |
| `internal/scanner/configscan.go` *(new)* | Dockerfile / YAML / Terraform secret and misconfig rules |
| `internal/scanner/cluster.go` *(new)* | Collapse overlapping findings by file+line+category |
| `internal/scanner/calibration.go` *(new)* | Per-rule precision table + calibrated confidence |
| `internal/scanner/finding.go` | Add `CWE`, `OWASP`, `RuleAliases` fields (additive JSON) |
| `internal/scanner/engine.go` | Wire clustering + calibration into `mergeScoreAndFilter` |
| `internal/proxy/dualengine.go` | Stricter prompt, schema parse, grounding check |
| `internal/proxy/grounding.go` *(new)* | Verify LLM finding line/snippet against source |
| `internal/proxy/dualengine_prompt_test.go` | Prompt contract + parse + grounding tests |
| `internal/eval/corpus.go` *(new)* | Labeled corpus types + loader |
| `internal/eval/metrics.go` *(new)* | Precision/recall/F1 per rule and overall |
| `internal/eval/eval_test.go` *(new)* | Corpus integrity + metric unit tests |
| `internal/eval/testdata/*.json` *(new)* | Labeled vulnerable/safe snippets |
| `scripts/verify_db.ps1` *(new)* | Docker Postgres+pgvector → migrate up/down → schema contract |
| `scripts/verify_supabase.ps1` *(new)* | Same checks against Supabase once creds exist |
| `docs/ACCURACY.md` *(new)* | Baseline numbers, methodology, how to re-run |

---

## Decisions

- **AST before more regex.** Adding regexes raises recall but lowers precision. The deterministic engine already has 61 rules and a 153-test accuracy suite; the binding problem is false positives. New Go AST analyzer targets four patterns where regex cannot distinguish tainted from constant input.
- **Grounding is mandatory.** An LLM finding is only counted if its `line` exists and its `snippet` (normalized) appears on that line ±1. Ungrounded findings are dropped and counted in `LLMStats.Ungrounded`.
- **Calibration is empirical, not invented.** Per-rule confidence starts from the existing heuristic and is multiplied by `precision_shrunk = (tp + 2*prior) / (tp + fp + 2)` computed from the corpus. With no corpus data the multiplier is 1.0 (no behavior change).
- **Clustering keeps the worst.** Same `(filename, line, category)` → keep highest severity, union `RuleAliases`, union analyzers, max confidence.
- **Eval is offline-first.** Deterministic eval runs in CI with no network. LLM eval is opt-in via `VIGILAGENT_EVAL_LIVE=1` + `FREELLMAPI_KEY`.
- **Supabase is blocked on credentials.** The repo's key is a placeholder. Local Docker Postgres is the live verification path; the Supabase script is delivered but marked BLOCKED until a real password/service key is provided.

---

## Task D1: Finding metadata + clustering

**Files:**
- Modify: `internal/scanner/finding.go`
- Create: `internal/scanner/cluster.go`
- Modify: `internal/scanner/engine.go`
- Test: `internal/scanner/cluster_test.go`

**Interfaces:**
- Produces: `type Finding struct { ... CWE string; OWASP string; RuleAliases []string }`
- Produces: `func ClusterFindings(in []Finding) []Finding`
- Consumes: `SeverityRank`, `unionSorted`

- [ ] Step 1: Write failing test `TestCluster_CollapsesSameLineCategory` — two findings, same file/line/category, different `RuleID`; expect one finding, `len(RuleAliases)==2`, highest severity wins.
- [ ] Step 2: Run `go test ./internal/scanner -run TestCluster -v` → FAIL (undefined).
- [ ] Step 3: Implement `ClusterFindings`; call it at the top of `mergeScoreAndFilter` before fingerprint dedupe. Preserve the surviving rule id (highest severity, then lexicographic) and list the rest in `RuleAliases`.
- [ ] Step 4: Run tests → PASS.
- [ ] Step 5: Add `TestCluster_KeepsDifferentLines` and `TestCluster_KeepsDifferentCategories` negatives.

## Task D2: Go AST analyzer

**Files:**
- Create: `internal/scanner/goast.go`
- Test: `internal/scanner/goast_test.go`

**Interfaces:**
- Produces: `func NewGoASTAnalyzer() Analyzer`
- Rule ids: `goast_sql_sprintf`, `goast_exec_tainted`, `goast_rows_not_closed`, `goast_ssrf_tainted`

- [ ] Step 1: Write table-driven tests with 4 vulnerable snippets and 4 safe look-alikes (parameterized `db.Query("... WHERE id=$1", id)`, constant `exec.Command("ls")`, deferred `rows.Close()`, constant URL `http.Get("https://example.com")`).
- [ ] Step 2: Run → FAIL.
- [ ] Step 3: Implement using `go/parser` + `go/ast`. Taint sources: identifiers whose name matches `req|r.Form|r.URL|r.Body|params|input|userInput|query`. Sinks: `db.Query/Exec`, `exec.Command`, `http.Get/Post`, `os.Open`, `ioutil.ReadFile`. `goast_rows_not_closed`: `rows, err := db.Query` where the enclosing block has no `defer rows.Close()` and no `rows.Close()`.
- [ ] Step 4: If `parser.ParseFile` fails, return no findings and no error (not a Go file / unparsable is Semgrep's job). Run tests → PASS.
- [ ] Step 5: Add `TestGoAST_NotGoFile_Skips` and `TestGoAST_Available`.

## Task D3: Config/IaC scanner

**Files:**
- Create: `internal/scanner/configscan.go`
- Test: `internal/scanner/configscan_test.go`

**Interfaces:**
- Produces: `func NewConfigAnalyzer() Analyzer`
- Rules: `dockerfile_root_user`, `dockerfile_latest_tag`, `tf_public_bucket`, `yaml_plaintext_secret`

- [ ] Step 1: Positive + negative tests for each rule (e.g. `USER app` must not fire; `USER root` and no `USER` must fire).
- [ ] Step 2: Implement filename/extension gated (`Dockerfile*`, `*.tf`, `*.yaml|*.yml`); skip when content does not look like the format.
- [ ] Step 3: Wire into `DefaultEngine()`.
- [ ] Step 4: Run `go test ./internal/scanner` → PASS.

## Task D4: Confidence calibration

**Files:**
- Create: `internal/scanner/calibration.go`
- Test: `internal/scanner/calibration_test.go`
- Modify: `internal/scanner/engine.go`

**Interfaces:**
- Produces: `func CalibrateConfidence(ruleID string, base float64) float64`
- Produces: `func SetRulePrecision(table map[string]Precision)`
- Produces: `type Precision struct { TP, FP int }`

- [ ] Step 1: Test: with `{TP:0,FP:0}` multiplier is 1.0; with `{TP:9,FP:1}` confidence rises toward 1; with `{TP:1,FP:9}` confidence falls; result clamped to `[0.05, 0.99]`.
- [ ] Step 2: Implement shrinkage `(tp + 2*0.7) / (tp + fp + 2)` applied to base.
- [ ] Step 3: Call from `mergeScoreAndFilter` after `ConfidenceWithFile`.
- [ ] Step 4: Ensure no table → identical existing behavior (regression test on `TestAccuracy_*`).

## Task L1: Grounding check

**Files:**
- Create: `internal/proxy/grounding.go`
- Modify: `internal/proxy/dualengine.go`
- Test: `internal/proxy/grounding_test.go`

**Interfaces:**
- Produces: `func groundFindings(findings []Finding, code string) (kept []Finding, ungrounded int)`
- Adds `LLMStats.Ungrounded int`

- [ ] Step 1: Tests: valid line+snippet kept; line out of range dropped; snippet absent from line dropped; empty snippet kept (line-only evidence) but confidence penalized.
- [ ] Step 2: Normalize whitespace and compare case-sensitively against line ±1.
- [ ] Step 3: Call immediately after `ParseLLMFindings`; increment `ungrounded`; if all findings dropped and raw text was non-empty and not `[]`, mark `Degraded` only when `ungrounded > 0 && kept == 0` **and** the text claimed findings (not a clean `[]`).
- [ ] Step 4: Run `go test ./internal/proxy -run TestGround -v` → PASS.

## Task L2: Strict JSON contract + repair

**Files:**
- Modify: `internal/proxy/dualengine.go`
- Test: `internal/proxy/dualengine_test.go`

**Interfaces:**
- `ParseLLMFindings(text string) ([]Finding, bool)` unchanged signature.

- [ ] Step 1: Add failing tests for: fenced ```json block, leading prose, trailing comma, single object instead of array, `[]` clean, malformed → `ok=false`.
- [ ] Step 2: Implement `extractJSONArray` (first `[`…last `]`), `repairTrailingCommas`, object→array wrap.
- [ ] Step 3: Reject findings missing `rule_id`, `severity`, or `line` — count them as unparsed, not accepted.
- [ ] Step 4: Run tests → PASS.

## Task L3: Prompt contract upgrade

**Files:**
- Modify: `internal/proxy/dualengine.go` (`buildLLMAnalysisPrompt`)
- Test: `internal/proxy/dualengine_prompt_test.go`

- [ ] Step 1: Tests assert the prompt contains: severity rubric, "only report issues present in the provided code", "line must be the 1-based line number", "snippet must be copied verbatim", JSON-only instruction, and both nonce delimiters.
- [ ] Step 2: Rewrite prompt with explicit schema and 2 few-shot examples (one finding, one empty array). Keep nonce delimiters and injection guard.
- [ ] Step 3: Add prompt version constant `llmPromptVersion = "2"` recorded in `LLMStats`.
- [ ] Step 4: Run tests → PASS.

## Task L4: Merge fuzzy matching

**Files:**
- Modify: `internal/proxy/dualengine.go`
- Test: `internal/proxy/dualengine_test.go`

- [ ] Step 1: Test: deterministic finding line 10 + LLM finding line 11, same category → corroborated.
- [ ] Step 2: Extend `sameIssue` to allow ±2 line delta when category matches and normalized messages share ≥1 significant token.
- [ ] Step 3: Keep exact match as the fast path; ensure no cross-category merges.

## Task E1: Eval harness

**Files:**
- Create: `internal/eval/corpus.go`, `internal/eval/metrics.go`, `internal/eval/eval_test.go`
- Create: `internal/eval/testdata/corpus.json`

**Interfaces:**
- Produces: `type Case struct { Name, Language, Code string; Expect []Expectation; Forbid []string }`
- Produces: `type Expectation struct { RuleID string; Line int }`
- Produces: `func Run(cases []Case) Report`
- Produces: `type Report struct { Precision, Recall, F1 float64; PerRule map[string]RuleScore; ... }`

- [ ] Step 1: Unit tests for metrics with hand-computed TP/FP/FN.
- [ ] Step 2: Corpus of ≥40 cases: 20 vulnerable across languages, 20 safe look-alikes; each `Forbid` lists rules that must not fire.
- [ ] Step 3: `go test ./internal/eval -v` prints precision/recall/F1; fail if precision < 0.85 or recall < 0.70 on the deterministic engine.
- [ ] Step 4: Write baseline to `docs/ACCURACY.md`.

## Task E2: LLM eval (opt-in)

**Files:**
- Create: `internal/eval/live_test.go`
- Modify: `docs/ACCURACY.md`

- [ ] Step 1: Skip unless `VIGILAGENT_EVAL_LIVE=1` and `FREELLMAPI_KEY` set.
- [ ] Step 2: For each corpus case, call the dual engine via HTTP and compare against expectations.
- [ ] Step 3: Record precision/recall and ungrounded count.

## Task DB1: Live migration verification (Docker)

**Files:**
- Create: `scripts/verify_db.ps1`
- Modify: `docs/DEPLOYMENT.md` (one section)

- [ ] Step 1: Script starts `pgvector/pgvector:pg16`, waits for readiness, runs `go run ./cmd/migrate up`, runs down, up again.
- [ ] Step 2: Runs `go test -count=1 -run TestSchemaContract ./internal/database/...` against `VIGILAGENT_DATABASE_*`.
- [ ] Step 3: Prints PASS/FAIL per migration; exits non-zero on any failure.

## Task DB2: Supabase verification script

**Files:**
- Create: `scripts/verify_supabase.ps1`

- [ ] Step 1: Requires `VIGILAGENT_DATABASE_HOST`, `_PASSWORD`, `_USER=postgres`, `_NAME=postgres`, `_SSLMODE=require`; fails fast with a clear message if missing.
- [ ] Step 2: Runs the same migrate up/down/schema-contract sequence.
- [ ] Step 3: Document in `docs/supabase-setup.md` that the repo's `SUPABASE_PUBLISHABLE_KEY` is a placeholder and must be replaced.

---

## Verification Matrix

| Claim | Command | Pass condition |
|---|---|---|
| Deterministic accuracy | `go test ./internal/eval -v` | precision ≥0.85, recall ≥0.70 |
| No regression | `go test -short -count=1 ./...` | 0 FAIL |
| Static checks | `go vet ./...` | exit 0 |
| Race safety (new code) | `go test -short -race ./internal/scanner ./internal/proxy` | exit 0 |
| Builds | build api/proxy/mcp/migrate | 4 binaries |
| Migrations live | `scripts/verify_db.ps1` | up/down/up + schema contract pass |
| Supabase live | `scripts/verify_supabase.ps1` | **BLOCKED** until credentials |
| LLM accuracy live | `VIGILAGENT_EVAL_LIVE=1 go test ./internal/eval -run Live` | recorded numbers |

## Team Assignment (waves, max 2 concurrent)

- **Wave 1** — Deterministic engine engineer (D1–D4); LLM engine engineer (L1–L4).
- **Wave 2** — Eval engineer (E1–E2); Platform/DB engineer (DB1–DB2).
- **Wave 3** — Integration: full verification, security review of new analyzers, honest report.

## Risks

- AST analyzer could introduce parse-cost regressions on large files → cap at `maxCodeSize`, benchmark.
- Grounding may drop legitimate findings when the model paraphrases the snippet → allow ±1 line and whitespace normalization; measure drop rate in eval.
- Calibration with a tiny corpus can overfit → shrinkage prior 0.7 and no table = 1.0.
- Docker may be slow/unavailable → DB task must fail with a clear BLOCKED message, never a fake PASS.
