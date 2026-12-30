package boundaries

import (
	"path"
	"strings"
)

// Entry identifies a violation without its line, so an edit above it does not
// make it look new.
type Entry struct {
	Rule string `json:"rule"`
	File string `json:"file"`
	// To and Direct are set for an import.
	To     string `json:"to,omitempty"`
	Direct bool   `json:"direct,omitempty"`
	// Symbol and Source, the trimmed source line, are set for a symbol.
	Symbol string `json:"symbol,omitempty"`
	Source string `json:"source,omitempty"`
}

// Entry returns the identity of v.
func (v Violation) Entry() Entry {
	return Entry{Rule: v.Rule.ID, File: v.From, To: stableTarget(v.To), Direct: v.Direct, Symbol: v.Symbol, Source: v.Source}
}

// stableTarget names a Go target by its package directory, however many files
// the package has: To is the file itself while there is only one, and a second
// file must not make an old import look new.
func stableTarget(to string) string {
	if path.Ext(to) == ".go" {
		return path.Dir(to) + "/"
	}
	return to
}

// renamedTarget returns the name to had before renamed, a map of new to old
// paths. A package directory was renamed when one of its files came from another.
func renamedTarget(to string, renamed map[string]string) string {
	if old, ok := renamed[to]; ok {
		return old
	}
	if !strings.HasSuffix(to, "/") {
		return to
	}
	first := ""
	for file := range renamed {
		if path.Ext(file) == ".go" && path.Dir(file)+"/" == to && (first == "" || file < first) {
			first = file
		}
	}
	if first == "" {
		return to
	}
	return path.Dir(renamed[first]) + "/"
}

// Entries returns the identity of each violation.
func Entries(violations []Violation) []Entry {
	entries := make([]Entry, len(violations))
	for i, v := range violations {
		entries[i] = v.Entry()
	}
	return entries
}

// Split separates violations into those not in before and those in it. Each
// entry accounts for one violation: a second setTimeout in a file that had one
// is new. renamed maps a new path to the one before uses. gone are the entries
// no violation matched.
func Split(violations []Violation, before []Entry, renamed map[string]string) (added, old []Violation, gone []Entry) {
	left := map[Entry]int{}
	for _, entry := range before {
		left[entry]++
	}
	matched := make([]bool, len(violations))
	entries := Entries(violations)
	for i := range entries {
		if from, ok := renamed[entries[i].File]; ok {
			entries[i].File = from
		}
		// A file that moved into an existing package does not rename the package.
		if left[entries[i]] == 0 {
			entries[i].To = renamedTarget(entries[i].To, renamed)
		}
		if left[entries[i]] > 0 {
			left[entries[i]]--
			matched[i] = true
		}
	}
	// A line that was edited keeps its history as long as the file does not
	// use the symbol more often than before.
	loose := func(entry Entry) Entry { entry.Source = ""; return entry }
	edited := map[Entry][]Entry{}
	for _, entry := range before {
		if left[entry] > 0 {
			left[entry]--
			edited[loose(entry)] = append(edited[loose(entry)], entry)
		}
	}
	for i, entry := range entries {
		if key := loose(entry); !matched[i] && len(edited[key]) > 0 {
			edited[key] = edited[key][1:]
			matched[i] = true
		}
	}
	for i, v := range violations {
		if matched[i] {
			old = append(old, v)
		} else {
			added = append(added, v)
		}
	}
	for _, entry := range before {
		if key := loose(entry); len(edited[key]) > 0 && edited[key][0] == entry {
			edited[key] = edited[key][1:]
			gone = append(gone, entry)
		}
	}
	return added, old, gone
}
