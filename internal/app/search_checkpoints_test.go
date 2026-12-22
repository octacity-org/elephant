package app_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage/zova"
)

// A plain text search also finds checkpoints, which record failures and
// commands no entry holds. They are a separate, shortened group.
func TestSearchFindsCheckpoints(t *testing.T) {
	ctx := context.Background()
	cwd := searchRepo(t)
	store, err := zova.Open(filepath.Join(t.TempDir(), "checkpoints.zova"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := app.New(store)
	add := func(in app.CheckpointInput) string {
		t.Helper()
		c, err := s.AddCheckpoint(ctx, cwd, in)
		if err != nil {
			t.Fatal(err)
		}
		return c.Checkpoint.ID
	}
	search := func(f app.SearchFilters) []model.CheckpointMatch {
		t.Helper()
		out, err := s.Search(ctx, cwd, f)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		return out.Checkpoints
	}
	if _, err := s.Add(ctx, cwd, model.Fact, app.CreateInput{Title: "Signing", Body: "Notarization needs a certificate"}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("Unrelated filler text. ", 40)
	failed := add(app.CheckpointInput{Summary: long, Failures: []string{"Other problem", "Notarization <timeout> on v0.12.3 & retry"}, Commands: []string{"make sign"}})
	summary := add(app.CheckpointInput{Summary: "Notarization works", Completed: []string{"Shipped"}})
	for range 6 {
		add(app.CheckpointInput{Summary: "Routine session", Commands: []string{"go test ./..."}})
	}

	got := search(app.SearchFilters{Query: "notarization"})
	// A summary match counts more than a match in a list.
	if len(got) != 2 || got[0].ID != summary || got[1].ID != failed {
		t.Fatalf("checkpoints = %+v", got)
	}
	if got[0].Summary != "Notarization works" || len(got[0].Matches) != 0 || got[0].CreatedAt.IsZero() || got[0].EndCommit == nil {
		t.Fatalf("summary match = %+v", got[0])
	}
	if n := len([]rune(got[1].Summary)); n != app.RecallBodyRunes || !strings.HasSuffix(got[1].Summary, "…") {
		t.Fatalf("summary is %d runes", n)
	}
	if m := got[1].Matches; len(m) != 1 || m[0].Field != "failures" || !strings.Contains(m[0].Text, "Notarization <timeout>") {
		t.Fatalf("matches = %+v", m)
	}
	// Words may sit in different lists, other word forms match, and so do
	// parts of a word.
	for _, query := range []string{"sign notarization", "timeouts", "0.12", "otarizatio timeou"} {
		got := search(app.SearchFilters{Query: query})
		if len(got) == 0 || got[0].ID != failed {
			t.Fatalf("%q: %+v", query, got)
		}
	}
	// A match past the shown part of the summary is quoted.
	deep := add(app.CheckpointInput{Summary: long + "Quagga herd"})
	if got := search(app.SearchFilters{Query: "quagga"}); len(got) != 1 || got[0].ID != deep || len(got[0].Matches) != 1 || got[0].Matches[0].Field != "summary" || !strings.Contains(got[0].Matches[0].Text, "Quagga herd") {
		t.Fatalf("deep summary match = %+v", got)
	}
	if got := search(app.SearchFilters{Query: "routine"}); len(got) != 5 {
		t.Fatalf("%d checkpoints, want 5", len(got))
	}
	if got := search(app.SearchFilters{Query: "zebra"}); len(got) != 0 {
		t.Fatalf("no match: %+v", got)
	}

	// Filters describe entries, and later pages continue the entries only.
	after := time.Now().Add(-time.Hour)
	for name, f := range map[string]app.SearchFilters{
		"no query": {}, "kind": {Kind: model.Fact}, "actor": {Actor: "a"}, "file": {File: "a.go"},
		"tag": {Tags: []string{"x"}}, "version": {TargetVersion: "v1"}, "time": {UpdatedAfter: &after},
		"commit": {Commit: "HEAD"}, "global": {Global: true}, "offset": {Offset: 1},
	} {
		if name != "no query" {
			f.Query = "notarization"
		}
		if got := search(f); got != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
