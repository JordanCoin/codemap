package main

import (
	"fmt"
	"strings"

	"codemap/scanner"
)

// blastAffectedUnlimited is the MaxAffected value that lists every affected
// file. It is the default: a file the change can break is the one line of this
// bundle a reader cannot recover from the rest of it.
const blastAffectedUnlimited = -1

// maxAffectedViaNames bounds how many changed files one affected file is
// attributed to in markdown and text. The affected file itself is always
// named; the remainder is counted, and --json holds every pair.
const maxAffectedViaNames = 5

// blastAffectedFile is one file outside the diff with every changed file it
// imports.
type blastAffectedFile struct {
	path string
	vias []blastRadiusRelation
}

// blastAffectedLine is one printed line. listsFile marks a line that names an
// affected file, so a cut can count what it dropped.
type blastAffectedLine struct {
	text      string
	listsFile bool
}

// groupAffectedByFile turns (affected, changed) pairs into one entry per
// affected file, in order of first appearance.
func groupAffectedByFile(relations []blastRadiusRelation) []blastAffectedFile {
	index := make(map[string]int, len(relations))
	var files []blastAffectedFile
	for _, relation := range relations {
		i, ok := index[relation.Path]
		if !ok {
			i = len(files)
			index[relation.Path] = i
			files = append(files, blastAffectedFile{path: relation.Path})
		}
		files[i].vias = append(files[i].vias, relation)
	}
	return files
}

// capAffectedFiles keeps every relation of the first max affected files. A
// file that imports several changed files counts once.
func capAffectedFiles(relations []blastRadiusRelation, max int) []blastRadiusRelation {
	if max < 0 {
		return append([]blastRadiusRelation(nil), relations...)
	}
	kept := make(map[string]bool)
	var out []blastRadiusRelation
	for _, relation := range relations {
		if !kept[relation.Path] {
			if len(kept) >= max {
				continue
			}
			kept[relation.Path] = true
		}
		out = append(out, relation)
	}
	return out
}

// affectedViaNames names the changed files behind an affected file, with the
// changed files of one Go package collapsed into one entry.
func affectedViaNames(vias []blastRadiusRelation) (names []string, more int) {
	paths := make([]string, 0, len(vias))
	for _, via := range vias {
		paths = append(paths, via.Via)
	}
	names = scanner.CollapseGoPackageFiles(paths)
	if len(names) > maxAffectedViaNames {
		more = len(names) - maxAffectedViaNames
		names = names[:maxAffectedViaNames]
	}
	return names, more
}

func affectedViaMarkdown(vias []blastRadiusRelation) string {
	names, more := affectedViaNames(vias)
	noun := "changed file"
	if len(vias) > 1 {
		noun = "changed files"
	}
	text := fmt.Sprintf("%s `%s`", noun, strings.Join(names, "`, `"))
	if more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	// The count belongs to one changed file or package; after a list of
	// several it would not say which.
	if len(names) == 1 && vias[0].ViaIsHub {
		text += fmt.Sprintf(" [hub, %d dependents]", vias[0].ViaImporterCount)
	}
	return text
}

// affectedMarkdownLines names every affected file once. Files that import the
// same changed files share one heading, so a hub's dependents cost a path each.
func affectedMarkdownLines(relations []blastRadiusRelation) []blastAffectedLine {
	type group struct {
		vias  []blastRadiusRelation
		paths []string
	}
	index := make(map[string]int)
	var groups []group
	for _, file := range groupAffectedByFile(relations) {
		var key strings.Builder
		for _, via := range file.vias {
			key.WriteString(via.Via)
			key.WriteByte(0)
		}
		i, ok := index[key.String()]
		if !ok {
			i = len(groups)
			index[key.String()] = i
			groups = append(groups, group{vias: file.vias})
		}
		groups[i].paths = append(groups[i].paths, file.path)
	}

	var lines []blastAffectedLine
	for _, g := range groups {
		via := affectedViaMarkdown(g.vias)
		if len(g.paths) == 1 {
			lines = append(lines, blastAffectedLine{fmt.Sprintf("- `%s` depends on %s\n", g.paths[0], via), true})
			continue
		}
		lines = append(lines, blastAffectedLine{fmt.Sprintf("- %d files depend on %s:\n", len(g.paths), via), false})
		for _, p := range g.paths {
			lines = append(lines, blastAffectedLine{fmt.Sprintf("  - `%s`\n", p), true})
		}
	}
	return lines
}

func affectedTextLines(relations []blastRadiusRelation) []blastAffectedLine {
	var lines []blastAffectedLine
	for _, file := range groupAffectedByFile(relations) {
		names, more := affectedViaNames(file.vias)
		text := fmt.Sprintf("%s <= %s", file.path, strings.Join(names, ", "))
		if more > 0 {
			text += fmt.Sprintf(" (+%d more)", more)
		}
		lines = append(lines, blastAffectedLine{text + "\n", true})
	}
	return lines
}

// appendAffected writes the affected-file section. By default it is written
// whole and not charged to the total budget, so a long list neither gets cut
// nor pushes out the diff. A total cap the caller set is a hard cap: the list
// then stops at a whole line and states how many files it dropped.
func (b *blastOutputBuilder) appendAffected(heading string, lines []blastAffectedLine, bundle blastRadiusBundle) bool {
	total := bundle.Summary.ImpactedOutsideDiffTotal
	var body strings.Builder
	body.WriteString(heading)
	for _, line := range lines {
		body.WriteString(line.text)
	}
	if shown := bundle.Summary.ImpactedOutsideDiffShown; shown < total {
		_, _ = fmt.Fprintf(&body, "... %d of %d affected files not listed (--max-affected %d)\n", total-shown, total, bundle.Limits.MaxAffected)
	}
	body.WriteString("\n")

	if !bundle.Limits.totalCharsSet {
		b.builder.WriteString(body.String())
		return true
	}
	if runeLen(body.String()) <= b.remaining {
		return b.Append(body.String(), "affected outside diff")
	}

	marker := func(listed int) string {
		return fmt.Sprintf("... %d of %d affected files not listed (--max-total-chars %d)\n", total-listed, total, b.total)
	}
	// marker(0) is the longest marker this list can end with.
	room := b.remaining - runeLen(marker(0))
	listed := 0
	if room >= runeLen(heading) {
		b.builder.WriteString(heading)
		room -= runeLen(heading)
		for _, line := range lines {
			if runeLen(line.text) > room {
				break
			}
			b.builder.WriteString(line.text)
			room -= runeLen(line.text)
			if line.listsFile {
				listed++
			}
		}
	}
	b.builder.WriteString(marker(listed))
	b.remaining = 0
	return false
}
