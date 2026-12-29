package codemapmcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/ask"
)

func TestHandleAskMatchAndNoMatch(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                 "module fixture\n\ngo 1.24\n",
		"theme/use_theme.go":     "package theme\n\nfunc UseTheme() {}\nfunc SaveTheme() {}\n",
		"storage/preferences.go": "package storage\n\nfunc LoadTheme() {}\n",
		"net/client.go":          "package net\n\nfunc FetchJSON() {}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	match, structured, err := handleAsk(context.Background(), nil, AskInput{Path: root, Query: "UseTheme SaveTheme", Budget: 900})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, match)
	if !strings.Contains(text, "EXPERIMENTAL") || !strings.Contains(text, ask.StatusMatch) {
		t.Fatalf("match text =\n%s", text)
	}
	answer, ok := structured.(ask.Answer)
	if !ok || answer.Status != ask.StatusMatch || len(answer.Cards) == 0 {
		t.Fatalf("structured = %#v", structured)
	}

	miss, structured, err := handleAsk(context.Background(), nil, AskInput{Path: root, Query: "quantum flux capacitor zucchini"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resultText(t, miss), ask.StatusNoMatch) {
		t.Fatalf("no-match text =\n%s", resultText(t, miss))
	}
	missAnswer, ok := structured.(ask.Answer)
	if !ok || missAnswer.Status != ask.StatusNoMatch || len(missAnswer.Cards) != 0 {
		t.Fatalf("no-match structured = %#v", structured)
	}
}

func TestHandleAskBoundsStructuredContent(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "theme.go"), []byte("package theme\n\nfunc UseTheme() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, structured, err := handleAsk(context.Background(), nil, AskInput{Path: root, Query: "UseTheme " + strings.Repeat("x", 1<<20)})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, result); len(data) > ask.DefaultBudgetBytes || len(text) > ask.DefaultBudgetBytes {
		t.Fatalf("structured %d bytes, text %d bytes, budget %d", len(data), len(text), ask.DefaultBudgetBytes)
	}
}

func TestHandleAskHoldsStructuredContentToTheBudget(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "theme.go"), []byte("package theme\n\nfunc UseTheme() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for budget := 400; budget <= 800; budget += 20 {
		_, structured, err := handleAsk(context.Background(), nil, AskInput{Path: root, Query: "UseTheme", Budget: budget})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(structured)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := structured.(ask.Answer); !ok || len(data) > budget {
			t.Fatalf("budget %d: structured content is %d bytes: %s", budget, len(data), data)
		}
	}
}

func TestHandleAskRejectsEmptyQuery(t *testing.T) {
	result, _, err := handleAsk(context.Background(), nil, AskInput{Path: t.TempDir(), Query: "  "})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(resultText(t, result), "needs a query") {
		t.Fatalf("result = %#v", result)
	}
}

func TestHandleAskCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, _, err := handleAsk(ctx, nil, AskInput{Path: t.TempDir(), Query: "UseTheme SaveTheme"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(strings.ToLower(resultText(t, result)), "cancel") {
		t.Fatalf("result = %#v", result)
	}
}
