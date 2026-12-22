package app_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage/zova"
)

// Adding an entry names the stored entries with the most similar text, so the
// agent can link them or notice a duplicate.
func TestAddSuggestsSimilarEntries(t *testing.T) {
	ctx := context.Background()
	cwd := searchRepo(t)
	store, err := zova.Open(filepath.Join(t.TempDir(), "similar.zova"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := app.New(store)
	add := func(kind model.Kind, in app.CreateInput) app.Record {
		t.Helper()
		r, err := s.Add(ctx, cwd, kind, in)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	titles := func(r app.Record) []string {
		out := []string{}
		for _, e := range r.Similar {
			out = append(out, e.Title)
		}
		return out
	}
	if first := add(model.Fact, app.CreateInput{Title: "Kernel panics from searchfs", Body: "Calling searchfs on macOS crashed the kernel during a scan"}); first.Similar != nil {
		t.Fatalf("suggestions without other entries: %+v", first.Similar)
	}
	for i := range 6 {
		add(model.Fact, app.CreateInput{Title: fmt.Sprintf("Unrelated%d topic%d", i, i), Body: fmt.Sprintf("palette%d typography%d", i, i)})
	}

	ban := add(model.Decision, app.CreateInput{Title: "Never call searchfs on macOS", Body: "The scan crashed the kernel, so walk directories instead"})
	if len(ban.Similar) != 1 || ban.Similar[0].Title != "Kernel panics from searchfs" || ban.Similar[0].Kind != model.Fact || ban.Similar[0].Status != "active" || ban.Similar[0].ID == "" {
		t.Fatalf("similar = %+v", ban.Similar)
	}

	// Entries the new one already links to, and replaced or retired ones, are
	// not suggested.
	text := app.CreateInput{Title: "Walk directories instead of searchfs", Body: "searchfs crashed the kernel on macOS during a scan"}
	linked := text
	linked.Relations = []app.RelationInput{{Type: "implements", EntryID: ban.Entry.ID}}
	task := add(model.Task, linked)
	if got := titles(task); !slices.Equal(got, []string{"Kernel panics from searchfs"}) {
		t.Fatalf("linked entry suggested: %q", got)
	}
	replacing := text
	replacing.Supersedes = ban.Entry.ID
	if got := titles(add(model.Decision, replacing)); slices.Contains(got, "Never call searchfs on macOS") {
		t.Fatalf("replaced decision suggested: %q", got)
	}

	// At most three, and a long body with punctuation and quotes is fine.
	many := text
	many.Body += ` "quoted" AND (NOT) col:x * ^ ` + longWords(4000)
	if got := titles(add(model.Fact, many)); len(got) > 3 {
		t.Fatalf("too many suggestions: %q", got)
	}
	again := add(model.Fact, text)
	if len(again.Similar) != 3 {
		t.Fatalf("want three suggestions: %+v", again.Similar)
	}
	// Suggestions belong to the add response only.
	if got, err := s.Get(ctx, cwd, again.Entry.ID); err != nil || got.Similar != nil {
		t.Fatalf("inspect suggests: %+v %v", got.Similar, err)
	}

	// Global memory compares with global memory only.
	global := text
	global.Global = true
	if got := add(model.Fact, global); got.Similar != nil {
		t.Fatalf("global entry suggested project entries: %+v", got.Similar)
	}
	if got := titles(add(model.Fact, global)); !slices.Equal(got, []string{text.Title}) {
		t.Fatalf("global duplicate: %q", got)
	}
}

func longWords(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "w%d ", i)
	}
	return b.String()
}

// A result names the entries it is linked to in either direction, so an agent
// sees that an old decision was replaced without a second call.
func TestSearchShowsLinkedEntries(t *testing.T) {
	ctx := context.Background()
	cwd := searchRepo(t)
	store, err := zova.Open(filepath.Join(t.TempDir(), "links.zova"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := app.New(store)
	add := func(kind model.Kind, in app.CreateInput) model.Entry {
		t.Helper()
		in.Body = "body"
		r, err := s.Add(ctx, cwd, kind, in)
		if err != nil {
			t.Fatal(err)
		}
		return r.Entry
	}
	old := add(model.Decision, app.CreateInput{Title: "Zebra old", RelatedFiles: []string{"a.go"}, Tags: []string{"x"}})
	task := add(model.Task, app.CreateInput{Title: "Task for old", Relations: []app.RelationInput{{Type: "implements", EntryID: old.ID}}})
	replacement := add(model.Decision, app.CreateInput{Title: "Replacement", Supersedes: old.ID})
	add(model.Fact, app.CreateInput{Title: "Lonely"})
	if _, err := s.AddCheckpoint(ctx, cwd, app.CheckpointInput{Summary: "done", Relations: []app.RelationInput{{Type: "implements", EntryID: old.ID}}}); err != nil {
		t.Fatal(err)
	}

	find := func(query string) app.SearchResult {
		t.Helper()
		out, err := s.Search(ctx, cwd, app.SearchFilters{Query: query})
		if err != nil || len(out.Entries) != 1 {
			t.Fatalf("%s: %+v %v", query, out, err)
		}
		return out.Entries[0]
	}
	// The replacement comes first: it decides whether the result still holds.
	want := []app.LinkedEntry{
		{Type: "supersedes", Direction: "incoming", EntryRef: app.EntryRef{ID: replacement.ID, Kind: model.Decision, Status: "active", Title: "Replacement"}},
		{Type: "implements", Direction: "incoming", EntryRef: app.EntryRef{ID: task.ID, Kind: model.Task, Status: "open", Title: "Task for old"}},
	}
	if got := find("zebra").Links; !slices.Equal(got, want) {
		t.Fatalf("links = %+v", got)
	}
	want = []app.LinkedEntry{{Type: "supersedes", Direction: "outgoing", EntryRef: app.EntryRef{ID: old.ID, Kind: model.Decision, Status: "superseded", Title: "Zebra old"}}}
	if got := find("replacement").Links; !slices.Equal(got, want) {
		t.Fatalf("links = %+v", got)
	}
	if got := find("lonely").Links; got != nil {
		t.Fatalf("links = %+v", got)
	}
	// A heavily linked entry shows ten and says there are more.
	for i := range 12 {
		add(model.Task, app.CreateInput{Title: fmt.Sprintf("Follow%d", i), Relations: []app.RelationInput{{Type: "implements", EntryID: replacement.ID}}})
	}
	if got := find("replacement"); len(got.Links) != 10 || !got.LinksTruncated {
		t.Fatalf("%d links, truncated %v", len(got.Links), got.LinksTruncated)
	}
}
