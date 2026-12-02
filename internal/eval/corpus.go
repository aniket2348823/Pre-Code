// Package eval measures the accuracy of VigilAgent's deterministic analysis
// engine against a labeled corpus of vulnerable snippets and safe look-alikes.
//
// The corpus lives in testdata/corpus.json and is embedded into the test
// binary, so the evaluation is hermetic: no filesystem layout, no network, no
// external scanner binaries. Each case declares the findings it MUST produce
// (Expect) and the rules that MUST NOT fire (Forbid). Precision, recall, and
// F1 are derived from those labels by metrics.go.
package eval

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// corpusJSON is the labeled corpus. It is embedded rather than read at runtime
// so `go test ./internal/eval` works from any working directory.
//
//go:embed testdata/corpus.json
var corpusJSON []byte

// corpusVersion is the only corpus schema version this package understands.
const corpusVersion = 1

// Expectation is one finding a case must produce. Line is 1-based; a Line of 0
// means "any line" and is reserved for rules whose location is not meaningful.
type Expectation struct {
	RuleID string `json:"rule_id"`
	Line   int    `json:"line"`
}

// Case is one labeled snippet. Language selects the analyzer dialect ("go",
// "python", …); Filename is optional and, when empty, is inferred from
// Language so filename-gated analyzers still see a realistic path. A case with
// no expectations is a safe look-alike: any finding it produces is a false
// positive.
type Case struct {
	Name     string        `json:"name"`
	Language string        `json:"language"`
	Filename string        `json:"filename,omitempty"`
	Code     string        `json:"code"`
	Expect   []Expectation `json:"expect,omitempty"`
	Forbid   []string      `json:"forbid,omitempty"`
}

// corpusFile is the on-disk JSON envelope.
type corpusFile struct {
	Version int    `json:"version"`
	Cases   []Case `json:"cases"`
}

// defaultFilenames maps a language to a representative production filename.
// Filenames matter: the engine suppresses findings in testdata/generated files
// and gates config analyzers on extensions, so the default must look real.
var defaultFilenames = map[string]string{
	"go":         "main.go",
	"python":     "app.py",
	"javascript": "app.js",
	"typescript": "app.ts",
	"java":       "App.java",
	"php":        "index.php",
	"ruby":       "app.rb",
	"yaml":       "config.yaml",
	"dockerfile": "Dockerfile",
	"terraform":  "main.tf",
	"rust":       "main.rs",
}

// FilenameOrDefault returns the explicit filename, or one inferred from the
// language, or a neutral fallback.
func (c Case) FilenameOrDefault() string {
	if f := strings.TrimSpace(c.Filename); f != "" {
		return f
	}
	if f, ok := defaultFilenames[c.Language]; ok {
		return f
	}
	return "input.txt"
}

// Load returns the embedded labeled corpus.
func Load() ([]Case, error) {
	return parseCorpus(corpusJSON)
}

// parseCorpus decodes and structurally validates a corpus document. It rejects
// unknown fields so a typo in a label ("expct") cannot silently turn a
// vulnerable case into a safe one.
func parseCorpus(data []byte) ([]Case, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var file corpusFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("parse corpus: %w", err)
	}
	if file.Version != corpusVersion {
		return nil, fmt.Errorf("corpus version = %d, want %d", file.Version, corpusVersion)
	}
	if len(file.Cases) == 0 {
		return nil, fmt.Errorf("corpus has no cases")
	}

	seen := make(map[string]bool, len(file.Cases))
	for i := range file.Cases {
		c := &file.Cases[i]
		if strings.TrimSpace(c.Name) == "" {
			return nil, fmt.Errorf("case %d: empty name", i)
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("case %q: duplicate name", c.Name)
		}
		seen[c.Name] = true
		if strings.TrimSpace(c.Code) == "" {
			return nil, fmt.Errorf("case %q: empty code", c.Name)
		}
		c.Language = strings.ToLower(strings.TrimSpace(c.Language))
		if c.Language == "" {
			return nil, fmt.Errorf("case %q: empty language", c.Name)
		}
		if _, ok := defaultFilenames[c.Language]; !ok {
			return nil, fmt.Errorf("case %q: unsupported language %q", c.Name, c.Language)
		}
		for _, e := range c.Expect {
			if strings.TrimSpace(e.RuleID) == "" {
				return nil, fmt.Errorf("case %q: expectation with empty rule id", c.Name)
			}
			if e.Line < 0 {
				return nil, fmt.Errorf("case %q: expectation %q has negative line %d", c.Name, e.RuleID, e.Line)
			}
		}
	}
	return file.Cases, nil
}
