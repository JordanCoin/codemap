// Command edges prints the file links of codemap's dependency graph, one
// "source<TAB>target" per line, for bench/truth to be compared with. Unlike the
// watch daemon it has no size limit, and it measures the code it is built from.
//
//	go run ./bench/edges ROOT > codemap.edges
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"time"

	"codemap/scanner"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: edges ROOT")
		os.Exit(2)
	}
	start := time.Now()
	graph, err := scanner.BuildFileGraph(context.Background(), os.Args[1], scanner.Filters{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	for from, targets := range graph.Imports {
		for _, to := range targets {
			fmt.Fprintf(out, "%s\t%s\n", from, to)
		}
	}
	fmt.Fprintf(os.Stderr, "%d files with links, %s, coverage %s\n", len(graph.Imports), time.Since(start).Round(time.Millisecond), graph.Coverage.EffectiveStatus())
}
