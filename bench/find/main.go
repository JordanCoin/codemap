// Command find scores codemap find against questions whose right files are
// known. It scans each repository once and ranks every question in process, so
// hundreds of questions take seconds.
//
//	go run ./bench/find [-v] [-words long] [-try pair=3] QUESTIONS.json REPOS_DIR
//
// QUESTIONS.json is a list of {"repo", "q", "right"}; each repo is checked out
// in REPOS_DIR/<repo>. mine.py makes such a list from a repository's commits:
// the title is the question and the source files the commit changed are right.
//
// run.sh fetches the fixed sets of questions/ and scores them. With -out FILE
// each question's result is kept, and compare.py says whether two such files
// differ by more than chance.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

// result is where the first right file of a question ranked (0: nowhere) and
// how many of the right ones are in the top 10.
type result struct {
	Repo   string  `json:"repo"`
	Q      string  `json:"q"`
	Rank   int     `json:"rank"`
	Recall float64 `json:"recall10"`
}

type tally struct {
	questions, first, top5, top10 int
	recall10, reciprocal          float64
}

func (t *tally) add(ranked, right []string) (rank int, recall float64) {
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
	recall = float64(found) / float64(len(right))
	t.recall10 += recall
	if best < 0 {
		return 0, recall
	}
	t.reciprocal += 1 / float64(best+1)
	for limit, count := range map[int]*int{1: &t.first, 5: &t.top5, 10: &t.top10} {
		if best < limit {
			*count++
		}
	}
	return best + 1, recall
}

func (t tally) String() string {
	n := float64(max(1, t.questions))
	return fmt.Sprintf("%4d questions · right file first %3.0f%% · in top 5 %3.0f%% · in top 10 %3.0f%% · share of right files in top 10 %3.0f%% · mean reciprocal rank %.3f",
		t.questions, 100*float64(t.first)/n, 100*float64(t.top5)/n, 100*float64(t.top10)/n, 100*t.recall10/n, t.reciprocal/n)
}

func main() {
	verbose := flag.Bool("v", false, "list the questions whose first file is wrong")
	var tries []string
	flag.Func("try", "weights to score as well, such as pair=3,body=0.5; repeat for more", func(s string) error { tries = append(tries, s); return nil })
	only := flag.String("repo", "", "score the questions of this repository only")
	words := flag.String("words", "title", "title, or long for the title and the first paragraph")
	out := flag.String("out", "", "write each question's result to this file, for compare.py")
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(flag.Arg(0), flag.Arg(1), *only, *out, tries, *words == "long", *verbose); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(questionsFile, repos, only, out string, tries []string, long, verbose bool) error {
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
		if only != "" && q.Repo != only {
			continue
		}
		if byRepo[q.Repo] == nil {
			order = append(order, q.Repo)
		}
		byRepo[q.Repo] = append(byRepo[q.Repo], q)
	}
	ctx := context.Background()
	settings := []setting{{name: "", weights: find.DefaultWeights()}}
	for _, try := range tries {
		weights, err := parseWeights(try)
		if err != nil {
			return err
		}
		settings = append(settings, setting{name: try, weights: weights})
	}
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
		for i := range settings {
			at := &settings[i]
			var t tally
			started := time.Now()
			for _, q := range byRepo[repo] {
				text := q.Q
				if long && q.Long != "" {
					text = q.Long
				}
				var ranked []string
				for _, h := range find.RankDocs(docs, text, at.weights) {
					ranked = append(ranked, h.Path)
				}
				t.add(ranked, q.Right)
				rank, recall := at.all.add(ranked, q.Right)
				at.results = append(at.results, result{repo, q.Q, rank, recall})
				if verbose && (len(ranked) == 0 || !slices.Contains(q.Right, ranked[0])) {
					fmt.Printf("  %s: %q\n    got   %v\n    right %v\n", repo, text, ranked[:min(3, len(ranked))], q.Right)
				}
			}
			fmt.Printf("%-16s %s · %d files, %s a question %s\n", repo, t, len(docs), (time.Since(started) / time.Duration(len(byRepo[repo]))).Round(time.Millisecond), at.name)
		}
	}
	for i, at := range settings {
		fmt.Printf("%-16s %s %s\n", "all", at.all, at.name)
		if out == "" {
			continue
		}
		data, err := json.MarshalIndent(at.results, "", " ")
		if err != nil {
			return err
		}
		name := out
		if i > 0 {
			name = strings.TrimSuffix(out, ".json") + "-" + at.name + ".json"
		}
		if err := os.WriteFile(name, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// setting is one way to rank, and how it did.
type setting struct {
	name    string
	weights find.Weights
	all     tally
	results []result
}

func parseWeights(text string) (find.Weights, error) {
	set := map[string]float64{}
	for _, part := range strings.Split(text, ",") {
		name, value, _ := strings.Cut(part, "=")
		number, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return find.Weights{}, fmt.Errorf("%q: want name=number", part)
		}
		set[name] = number
	}
	return find.WeightsFrom(set)
}
