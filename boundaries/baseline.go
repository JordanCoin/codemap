package boundaries

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// BaselineFileName is the baseline next to boundaries.json.
const BaselineFileName = "boundaries-baseline.json"

const baselineSchema = "codemap.baseline/v1"

// Baseline is the violations a repository already had when it adopted a rule.
type Baseline struct {
	Schema     string  `json:"schema"`
	Violations []Entry `json:"violations"`
}

// ParseBaseline reads a baseline and rejects what it does not know, since a
// misread entry would hide or invent a violation.
func ParseBaseline(data []byte) ([]Entry, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var baseline Baseline
	if err := decoder.Decode(&baseline); err != nil {
		return nil, err
	}
	if baseline.Schema != baselineSchema {
		return nil, fmt.Errorf("schema is %q, want %q", baseline.Schema, baselineSchema)
	}
	return baseline.Violations, nil
}

// FormatBaseline writes one entry per line in a fixed order, so a change to
// the baseline reviews and merges as lines.
func FormatBaseline(entries []Entry) ([]byte, error) {
	lines := make([]string, len(entries))
	for i, entry := range entries {
		var line bytes.Buffer
		encoder := json.NewEncoder(&line)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(entry); err != nil {
			return nil, err
		}
		lines[i] = string(bytes.TrimSpace(line.Bytes()))
	}
	sort.Strings(lines)
	var out bytes.Buffer
	fmt.Fprintf(&out, "{\"schema\": %q, \"violations\": [", baselineSchema)
	for i, line := range lines {
		if i > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n  " + line)
	}
	out.WriteString("\n]}\n")
	return out.Bytes(), nil
}
