// Command find scores codemap find against questions whose right files are
// known. It scans each repository once and ranks every question in process, so
// hundreds of questions take seconds.
//
//	go run ./bench/find [-v] [-words long] QUESTIONS.json REPOS_DIR
//
// QUESTIONS.json is a list of {"repo", "q", "right"}; each repo is checked out
// in REPOS_DIR/<repo>. mine.py makes such a list from a repository's commits:
// the title is the question and the source files the commit changed are right.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"codemap/cmd"
	"codemap/config"
	"codemap/find"
	"codemap/scanner"
)

type question struct {
	Repo  string   `json:"repo"`
	Q     string   `json:"q"`
	Long  string   `json:"long"`
	Right []string `json:"right"`
}

type tally struct {
	questions, first, top5, top10 int
	recall10, reciprocal          float64
}

func (t *tally) add(ranked, right []string) {
	t.questions++
	best := -1
	found := 0
	for i, p := range ranked {
		if slices.Contains(right, p) {
			if best < 0 {
				best = i
			}
			if i < 10 {
				found++
			}
		}
	}
	t.recall10 += float64(found) / float64(len(right))
	if best < 0 {
		return
	}
	t.reciprocal += 1 / float64(best+1)
	for limit, count := range map[int]*int{1: &t.first, 5: &t.top5, 10: &t.top10} {
		if best < limit {
			*count++
		}
	}
}

func (t tally) String() string {
	n := float64(max(1, t.questions))
	return fmt.Sprintf("%4d questions · right file first %3.0f%% · in top 5 %3.0f%% · in top 10 %3.0f%% · share of right files in top 10 %3.0f%% · mean reciprocal rank %.3f",
		t.questions, 100*float64(t.first)/n, 100*float64(t.top5)/n, 100*float64(t.top10)/n, 100*t.recall10/n, t.reciprocal/n)
}

func main() {
	verbose := flag.Bool("v", false, "list the questions whose first file is wrong")
	words := flag.String("words", "title", "title, or long for the title and the first paragraph")
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(flag.Arg(0), flag.Arg(1), *words == "long", *verbose); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(questionsFile, repos string, long, verbose bool) error {
	data, err := os.ReadFile(questionsFile)
	if err != nil {
		return err
	}
	var questions []question
	if err := json.Unmarshal(data, &questions); err != nil {
		return err
	}
	byRepo := map[string][]question{}
	var order []string
	for _, q := range questions {
		if byRepo[q.Repo] == nil {
			order = append(order, q.Repo)
		}
		byRepo[q.Repo] = append(byRepo[q.Repo], q)
	}
	ctx := context.Background()
	var all tally
	for _, repo := range order {
		root, err := filepath.Abs(filepath.Join(repos, repo))
		if err != nil {
			return err
		}
		cmd.EnsureAutoConfig(root)
		cfg := config.Load(root)
		filters := scanner.Filters{Only: cfg.Only, Exclude: cfg.Exclude, MaxFiles: cfg.MaxFiles}
		outcome, err := scanner.ScanForDeps(ctx, root, filters)
		if err != nil {
			return err
		}
		docs, err := find.Load(ctx, root, filters, outcome.Analyses)
		if err != nil {
			return err
		}
		var t tally
		started := time.Now()
		for _, q := range byRepo[repo] {
			text := q.Q
			if long && q.Long != "" {
				text = q.Long
			}
			var ranked []string
			for _, h := range find.RankDocs(docs, text) {
				ranked = append(ranked, h.Path)
			}
			t.add(ranked, q.Right)
			all.add(ranked, q.Right)
			if verbose && (len(ranked) == 0 || !slices.Contains(q.Right, ranked[0])) {
				fmt.Printf("  %s: %q\n    got   %v\n    right %v\n", repo, text, ranked[:min(3, len(ranked))], q.Right)
			}
		}
		fmt.Printf("%-16s %s · %d files, %s a question\n", repo, t, len(docs), (time.Since(started) / time.Duration(len(byRepo[repo]))).Round(time.Millisecond))
	}
	fmt.Printf("%-16s %s\n", "all", all)
	return nil
}
