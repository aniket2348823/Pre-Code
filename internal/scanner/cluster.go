package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// clusterKey groups findings that describe the same defect location. Category
// is part of the key so unrelated defects on one line (e.g. an injection and a
// weak hash) stay separate.
type clusterKey struct {
	filename string
	line     int
	category string
}

// id returns a short, deterministic identifier for the cluster.
func (k clusterKey) id() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", k.filename, k.line, k.category)))
	return hex.EncodeToString(sum[:])[:12]
}

// ClusterFindings annotates findings that share (filename, line, category) with
// a shared ClusterID and lists the other rule ids in the group as RuleAliases.
//
// It never drops a finding. Overlapping rules on one line stay individually
// observable (so per-rule coverage and primary-fire contracts hold), while
// consumers that want one entry per defect can group by ClusterID. Findings
// that are alone in their group keep an empty ClusterID.
func ClusterFindings(in []Finding) []Finding {
	if len(in) == 0 {
		return in
	}

	keys := make([]clusterKey, len(in))
	counts := make(map[clusterKey]int, len(in))
	for i, f := range in {
		k := clusterKey{filename: f.Filename, line: f.Line, category: f.Category}
		keys[i] = k
		counts[k]++
	}

	out := make([]Finding, len(in))
	copy(out, in)
	for i := range out {
		k := keys[i]
		if counts[k] < 2 {
			continue
		}
		out[i].ClusterID = k.id()

		aliases := make([]string, 0, counts[k]-1)
		for _, other := range in {
			if other.RuleID == out[i].RuleID {
				continue
			}
			if (clusterKey{filename: other.Filename, line: other.Line, category: other.Category}) == k {
				aliases = append(aliases, other.RuleID)
				aliases = append(aliases, other.RuleAliases...)
			}
		}
		out[i].RuleAliases = unionSorted(out[i].RuleAliases, aliases)
		// The finding's own rule is never an alias of itself.
		if idx := indexString(out[i].RuleAliases, out[i].RuleID); idx >= 0 {
			out[i].RuleAliases = append(out[i].RuleAliases[:idx], out[i].RuleAliases[idx+1:]...)
		}
	}
	return out
}

// indexString returns the index of s in list, or -1.
func indexString(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}
