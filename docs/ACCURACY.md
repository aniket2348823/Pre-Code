# Accuracy Baseline

Measured accuracy for VigilAgent's analysis engines, with the methodology needed
to reproduce every number. This file is the source of truth for the plan
`docs/superpowers/plans/2026-12-02-accuracy-expansion.md` (tasks E1 and E2).

No number in this file is an estimate. Each one is printed by a test or is
explicitly marked **NOT MEASURED**.

---

## 1. Deterministic engine baseline

| Metric | Value |
|---|---|
| Precision | **1.0000** |
| Recall | **1.0000** |
| F1 | **1.0000** |
| True positives | 30 |
| False positives | 0 |
| False negatives | 0 |
| Cases | 52 (28 vulnerable, 24 safe look-alikes) |
| Measured on | 2026-12-02, Go 1.26.5, Windows amd64 |

Thresholds enforced by `TestDeterministicAccuracy`: **precision ≥ 0.85**,
**recall ≥ 0.70**. The measured run clears both with headroom.

> **Read this before quoting the 1.0.** The corpus is a curated regression
> suite, not a random sample of real code. `1.0000` means "no labeled
> regression exists in this corpus", not "the engine is perfect in the wild".
> Its value is that it is reproducible and that a future rule change which
> breaks a safe look-alike turns red immediately.

### 1.1 What was measured

`TestDeterministicAccuracy` pins `scanner.NewEngine(scanner.NewBuiltinAnalyzer())`
and runs every corpus case through it.

`scanner.DefaultEngine()` additionally wires the Go AST analyzer
(`internal/scanner/goast.go`), the config/IaC analyzer
(`internal/scanner/configscan.go`), and the external `bandit`/`semgrep`
adapters. Two reasons the measurement pins the built-in rules:

1. **Label contract.** Task E1 requires every corpus expectation to reference a
   rule id declared in `internal/scanner/builtin.go`. Findings from `goast_*`,
   `dockerfile_*`, `tf_*`, `yaml_*`, `bandit`, or `semgrep` have no label in
   this corpus, so including them would score correct detections as false
   positives and make the number meaningless.
2. **Hermeticity.** `semgrep --config auto` reaches the network and both
   external binaries are environment-dependent. The deterministic eval must run
   offline in CI with no external tooling.

Consequence: this baseline is a **lower bound** on the default engine's
detection breadth. Extending the labels to non-builtin rule ids is the next
step for measuring the AST/config analyzers; until then they are unscored.

### 1.2 Per-rule results

All 19 labeled rules scored 1.000 precision and 1.000 recall.

| Rule | TP | FP | FN |
|---|---:|---:|---:|
| `hardcoded_password` | 8 | 0 | 0 |
| `chmod_777` | 2 | 0 | 0 |
| `hardcoded_connection_string` | 2 | 0 | 0 |
| `private_key_literal` | 2 | 0 | 0 |
| `sql_injection_string_concat` | 2 | 0 | 0 |
| `aws_access_key` | 1 | 0 | 0 |
| `aws_secret_key` | 1 | 0 | 0 |
| `command_injection` | 1 | 0 | 0 |
| `command_injection_shell_concat` | 1 | 0 | 0 |
| `insecure_tls` | 1 | 0 | 0 |
| `python_command_injection` | 1 | 0 | 0 |
| `python_eval_exec` | 1 | 0 | 0 |
| `python_pickle_load` | 1 | 0 | 0 |
| `python_sql_injection_fstring` | 1 | 0 | 0 |
| `python_unsafe_yaml` | 1 | 0 | 0 |
| `slack_token` | 1 | 0 | 0 |
| `sql_injection` | 1 | 0 | 0 |
| `sql_rows_not_closed` | 1 | 0 | 0 |
| `xss_unsafe_js` | 1 | 0 | 0 |

---

## 2. Corpus

`internal/eval/testdata/corpus.json` — embedded with `go:embed`, so the test is
hermetic.

**Composition:** 52 cases = 28 vulnerable + 24 safe look-alikes.

| Language | Vulnerable | Safe |
|---|---:|---:|
| Go | 6 | 9 |
| Python | 5 | 4 |
| JavaScript | 3 | 3 |
| Java | 4 | 1 |
| PHP | 2 | 1 |
| Ruby | 2 | 1 |
| YAML | 2 | 2 |
| Dockerfile | 2 | 2 |
| Terraform | 2 | 1 |

**Vulnerable cases** cover SQL injection (sprintf, string concatenation,
f-string), command injection (direct and shell concatenation), unclosed
`sql.Rows`, hardcoded passwords/connection strings/API keys/Slack tokens/AWS
keys/private keys, disabled TLS verification, unsafe deserialization
(`pickle`, `yaml.load`), `eval` on request input, `innerHTML` XSS, and
`chmod 777`.

**Safe look-alikes** are the review-focus negatives: parameterized queries in
Go/Python/Java/PHP/Ruby, constant `exec.Command` arguments, constant URLs,
deferred `rows.Close()`/`f.Close()`/`mu.Unlock()`, a password equality check,
`sha256`, `yaml.safe_load`, `ast.literal_eval`, `subprocess.run([...], shell=False)`,
`textContent`, secrets from `process.env` / `${VAR}` / `_FILE` mounts, a
private Terraform bucket, a pinned non-root Dockerfile, and a SQL test fixture.
Every safe case names a `Forbid` list of rules that would plausibly misfire.

### 2.1 Scoring rules

Implemented in `internal/eval/metrics.go`; unit-tested with hand-counted
examples in `internal/eval/eval_test.go`.

- A finding matches an expectation when the rule ids are equal **after
  stripping the `+llm` corroboration marker** and the reported line is within
  **±2** of the labeled line. A labeled line of `0` means "any line".
- Each finding satisfies at most one expectation; each expectation is satisfied
  at most once.
- A rule in `Forbid` can never satisfy an expectation, and **any** firing of a
  forbidden rule is a false positive.
- Repeated findings (same rule, same line) are **deduplicated per case** before
  scoring, so overlapping analyzers cannot inflate the FP count.
- An unlabeled finding is a false positive; an unmatched expectation is a false
  negative. `precision = TP/(TP+FP)`, `recall = TP/(TP+FN)`,
  `F1 = 2PR/(P+R)`; undefined ratios are `0`, never `NaN`.

---

## 3. Re-running the deterministic baseline

```bash
gofmt -l internal/eval          # expect no output
go vet ./internal/eval/...
go test -short -count=1 -v ./internal/eval/...
```

`TestDeterministicAccuracy` prints the overall numbers, the per-rule table, and
one line per missed expectation or unexpected finding. It fails if precision
< 0.85 or recall < 0.70.

Expected tail of a healthy run:

```
deterministic accuracy: cases=52 tp=30 fp=0 fn=0 precision=1.0000 recall=1.0000 f1=1.0000
--- PASS: TestDeterministicAccuracy
```

To add a case, append to `internal/eval/testdata/corpus.json` (schema version
1). `TestCorpus_Integrity` enforces: non-empty code, unique names, supported
language, expectations that name a real `builtin.go` rule and a line inside the
snippet, safe cases that name at least one `Forbid` rule, at least 20 cases on
each side, and coverage of all nine languages.

---

## 4. LLM (dual-engine) eval — opt-in, NOT MEASURED

`internal/eval/live_test.go::TestLiveLLMAnalysis` implements plan task E2. It
uses the real dual-engine path (`proxy.NewDualEngineAnalyzer` +
`llm.ModelRouter`), scores the merged findings with the same matcher, and logs
precision/recall/F1, the ungrounded count, and the degraded count.

**Status: NOT MEASURED.** No `FREELLMAPI_KEY` is configured in this environment,
so the test skips by design. No live accuracy number is claimed here.

Gates (both required):

| Variable | Meaning |
|---|---|
| `VIGILAGENT_EVAL_LIVE=1` | explicit opt-in; never runs in CI or `-short` |
| `FREELLMAPI_KEY` | LLM credential (also passed as the BYOK key) |

Endpoint variables read by the test:

| Variable | Meaning |
|---|---|
| `VIGILAGENT_LLM_CUSTOM_BASE_URL` | OpenAI-compatible base URL. Default `http://127.0.0.1:31415/v1` |
| `VIGILAGENT_LLM_CUSTOM_MODEL` | model id to request. **Required** — the test skips rather than guessing |
| `VIGILAGENT_EVAL_BACKEND_URL` | optional running VigilAgent API for the deterministic half; when unset the dual engine records a degraded deterministic run and uses its in-process fallback |

Run it with:

```powershell
$env:VIGILAGENT_EVAL_LIVE = "1"
$env:FREELLMAPI_KEY = "<key>"
$env:VIGILAGENT_LLM_CUSTOM_BASE_URL = "http://127.0.0.1:31415/v1"
$env:VIGILAGENT_LLM_CUSTOM_MODEL = "<model-id>"
go test -count=1 -run Live -v ./internal/eval/...
```

Honesty guards in the test:

- It skips (not passes) when a gate or the model id is missing.
- It **fails** if the LLM engine errored on every completed case — that is a
  non-measurement, not a clean result.
- It does not assert an accuracy threshold; the plan records the live number
  instead of gating on it.
- Ungrounded (hallucinated-evidence) findings are reported, because grounding
  drops them before scoring.

---

## 5. Known limitations

1. **Curated corpus, not a sample.** The 1.0 is a regression signal.
2. **Built-in rules only.** `goast_*`, `dockerfile_*`, `tf_*`, `yaml_*`,
   `bandit`, and `semgrep` findings are outside the labels (see §1.1).
3. **Small per-rule samples.** Most rules have one or two labeled cases; the
   per-rule table is directional, not a statistically robust estimate.
4. **Line tolerance ±2** can mask a genuine off-by-a-few-lines report. It was
   chosen to absorb import/blank-line drift, per the plan.
5. **Live LLM accuracy is unmeasured** until credentials exist.
