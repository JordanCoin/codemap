package codemapmcp

import (
	"sort"

	"codemap/handoff"
	"codemap/scanner"
)

const maxStructuredItems = 500

type StructureOutput struct {
	Kind    string          `json:"kind"`
	Project scanner.Project `json:"project"`
	Hubs    []string        `json:"hubs"`
	// HubEntries is Hubs as the text output lists them: a multi-file Go
	// package is one entry whose files share one importer set.
	HubEntries   []scanner.HubEntry `json:"hub_entries"`
	Truncated    bool               `json:"truncated"`
	OmittedCount int                `json:"omitted_count"`
}

type DiffOutput struct {
	Kind         string          `json:"kind"`
	Ref          string          `json:"ref"`
	Project      scanner.Project `json:"project"`
	Truncated    bool            `json:"truncated"`
	OmittedCount int             `json:"omitted_count"`
}

type ImportersOutput struct {
	Kind          string   `json:"kind"`
	Root          string   `json:"root"`
	Mode          string   `json:"mode"`
	File          string   `json:"file"`
	Importers     []string `json:"importers"`
	Imports       []string `json:"imports"`
	HubImports    []string `json:"hub_imports"`
	ImporterCount int      `json:"importer_count"`
	IsHub         bool     `json:"is_hub"`
	// Granularity is "package" when importer_count counts importers of the
	// Go package (Package) that File belongs to, else "file". PackageHub is
	// true when that package is a hub though File itself is not claimed one.
	Granularity string `json:"granularity"`
	Package     string `json:"package,omitempty"`
	PackageHub  bool   `json:"package_hub,omitempty"`
	// NotIndexed mirrors scanner.ImportersReport.NotIndexed: true when the
	// queried file was never part of the scanned set, so importer_count 0 is
	// a coverage gap, not a confirmed zero. NotIndexedReason names the one
	// cause (path does not exist, excluded by config, ...). Kind is
	// "not_indexed" in that case.
	NotIndexed       bool     `json:"not_indexed"`
	NotIndexedReason string   `json:"not_indexed_reason,omitempty"`
	CoverageStatus   string   `json:"coverage_status"`
	CoverageNotes    []string `json:"coverage_notes"`
	Truncated        bool     `json:"truncated"`
	OmittedCount     int      `json:"omitted_count"`
}

type HandoffOutput struct {
	Kind         string                  `json:"kind"`
	Artifact     *handoff.Artifact       `json:"artifact,omitempty"`
	Prefix       *handoff.PrefixSnapshot `json:"prefix,omitempty"`
	Delta        *handoff.DeltaSnapshot  `json:"delta,omitempty"`
	FileDetail   *handoff.FileDetail     `json:"file_detail,omitempty"`
	Message      string                  `json:"message,omitempty"`
	Truncated    bool                    `json:"truncated"`
	OmittedCount int                     `json:"omitted_count"`
}

func boundedProject(project scanner.Project) (scanner.Project, int) {
	bounded := project
	var omittedCount int
	bounded.Files, omittedCount = boundedSlice(project.Files)
	bounded.Impact, omittedCount = addBounded(project.Impact, omittedCount)
	bounded.Deleted, omittedCount = addBounded(project.Deleted, omittedCount)
	bounded.ChangedNotScanned, omittedCount = addBounded(project.ChangedNotScanned, omittedCount)
	return bounded, omittedCount
}

func newStructureOutput(project scanner.Project, hubs []string, entries []scanner.HubEntry) StructureOutput {
	bounded, omittedCount := boundedProject(project)
	boundedHubs, omittedCount := addBounded(hubs, omittedCount)
	boundedEntries, omittedCount := addMirrorBounded(entries, len(hubs), omittedCount)
	return StructureOutput{Kind: "structure", Project: bounded, Hubs: boundedHubs, HubEntries: boundedEntries, Truncated: omittedCount > 0, OmittedCount: omittedCount}
}

func newDiffOutput(kind, ref string, project scanner.Project) DiffOutput {
	bounded, omittedCount := boundedProject(project)
	return DiffOutput{Kind: kind, Ref: ref, Project: bounded, Truncated: omittedCount > 0, OmittedCount: omittedCount}
}

func newImportersOutput(root, file string, graph *scanner.FileGraph) ImportersOutput {
	importers := append([]string(nil), graph.Importers[file]...)
	imports := append([]string(nil), graph.Imports[file]...)
	hubImports := make([]string, 0, len(imports))
	for _, imported := range imports {
		if graph.IsHub(imported) {
			hubImports = append(hubImports, imported)
		}
	}
	sort.Strings(importers)
	sort.Strings(imports)
	sort.Strings(hubImports)
	boundedImporters, omittedCount := boundedSlice(importers)
	boundedImports, omittedCount := addBounded(imports, omittedCount)
	boundedHubs, omittedCount := addBounded(hubImports, omittedCount)
	kind := "importers"
	if len(importers) == 0 {
		kind = "empty"
	}
	coverage := graph.FileCoverage(file)
	granularity, pkg, packageHub := "file", "", false
	if goPkg, pkgFiles, ok := graph.GoPackage(file); ok {
		granularity, pkg = "package", goPkg
		packageHub = len(pkgFiles) > 1 && graph.IsHub(file)
	}
	return ImportersOutput{
		Kind: kind, Root: root, Mode: "importers", File: file,
		Importers: boundedImporters, Imports: boundedImports, HubImports: boundedHubs,
		ImporterCount: len(importers), IsHub: graph.IsFileHub(file),
		Granularity: granularity, Package: pkg, PackageHub: packageHub,
		CoverageStatus: string(coverage.EffectiveStatus()), CoverageNotes: nonNilCopy(coverage.Notes),
		Truncated: omittedCount > 0, OmittedCount: omittedCount,
	}
}

func newHandoffOutput(kind string, artifact *handoff.Artifact) HandoffOutput {
	output := HandoffOutput{Kind: kind}
	var omittedCount int
	switch kind {
	case "artifact":
		output.Artifact, omittedCount = boundedArtifact(artifact)
	case "prefix":
		bounded, omitted := boundedPrefix(artifact.Prefix)
		output.Prefix = &bounded
		omittedCount = omitted
	case "delta":
		bounded, omitted := addBoundedDelta(artifact.Delta, 0)
		output.Delta = &bounded
		omittedCount = omitted
	}
	output.Truncated = omittedCount > 0
	output.OmittedCount = omittedCount
	return output
}

func boundedFileDetail(detail *handoff.FileDetail) HandoffOutput {
	bounded := *detail
	var omittedCount int
	bounded.Importers, omittedCount = boundedSlice(detail.Importers)
	bounded.Imports, omittedCount = addBounded(detail.Imports, omittedCount)
	bounded.RecentEvents, omittedCount = addBounded(detail.RecentEvents, omittedCount)
	return HandoffOutput{Kind: "file_detail", FileDetail: &bounded, Truncated: omittedCount > 0, OmittedCount: omittedCount}
}

func boundedSlice[T any](values []T) ([]T, int) {
	if len(values) <= maxStructuredItems {
		return nonNilCopy(values), 0
	}
	return nonNilCopy(values[:maxStructuredItems]), len(values) - maxStructuredItems
}

func nonNilCopy[T any](values []T) []T {
	return append(make([]T, 0, len(values)), values...)
}

func boundedArtifact(artifact *handoff.Artifact) (*handoff.Artifact, int) {
	bounded := *artifact
	omittedCount := 0
	bounded.Prefix, omittedCount = boundedPrefix(artifact.Prefix)
	bounded.Delta, omittedCount = addBoundedDelta(artifact.Delta, omittedCount)
	bounded.AgentHistory, omittedCount = addBounded(artifact.AgentHistory, omittedCount)
	for index := range bounded.AgentHistory {
		bounded.AgentHistory[index].FilesEdited, omittedCount = addBounded(bounded.AgentHistory[index].FilesEdited, omittedCount)
	}
	bounded.ChangedFiles, omittedCount = addMirrorBounded(artifact.ChangedFiles, len(artifact.Delta.Changed), omittedCount)
	bounded.RiskFiles, omittedCount = addMirrorBounded(artifact.RiskFiles, len(artifact.Delta.RiskFiles), omittedCount)
	bounded.RecentEvents, omittedCount = addMirrorBounded(artifact.RecentEvents, len(artifact.Delta.RecentEvents), omittedCount)
	bounded.NextSteps, omittedCount = addMirrorBounded(artifact.NextSteps, len(artifact.Delta.NextSteps), omittedCount)
	bounded.OpenQuestions, omittedCount = addMirrorBounded(artifact.OpenQuestions, len(artifact.Delta.OpenQuestions), omittedCount)
	return &bounded, omittedCount
}

func boundedPrefix(prefix handoff.PrefixSnapshot) (handoff.PrefixSnapshot, int) {
	bounded := prefix
	var omittedCount int
	bounded.Hubs, omittedCount = boundedSlice(prefix.Hubs)
	return bounded, omittedCount
}

func addBoundedDelta(delta handoff.DeltaSnapshot, omittedCount int) (handoff.DeltaSnapshot, int) {
	bounded := delta
	bounded.Changed, omittedCount = addBounded(delta.Changed, omittedCount)
	bounded.RiskFiles, omittedCount = addBounded(delta.RiskFiles, omittedCount)
	bounded.RecentEvents, omittedCount = addBounded(delta.RecentEvents, omittedCount)
	bounded.NextSteps, omittedCount = addBounded(delta.NextSteps, omittedCount)
	bounded.OpenQuestions, omittedCount = addBounded(delta.OpenQuestions, omittedCount)
	return bounded, omittedCount
}

func addBounded[T any](values []T, omittedCount int) ([]T, int) {
	bounded, newlyOmitted := boundedSlice(values)
	return bounded, omittedCount + newlyOmitted
}

func addMirrorBounded[T any](values []T, mirroredLength, omittedCount int) ([]T, int) {
	bounded, newlyOmitted := boundedSlice(values)
	mirroredOmitted := max(0, mirroredLength-maxStructuredItems)
	return bounded, omittedCount + max(0, newlyOmitted-mirroredOmitted)
}
