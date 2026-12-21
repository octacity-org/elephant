package app_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"uuid"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage/zova"
)

func bodyRunes(entries ...model.Entry) (n int) {
	for _, e := range entries {
		n += utf8.RuneCountInString(e.Body)
	}
	return n
}

// Recall is an index: long bodies are shortened and inspect_entry returns
// them in full, so project memory can grow without filling an agent's context.
func TestRecallShortensLongBodies(t *testing.T) {
	ctx := context.Background()
	cwd := checkpointRepo(t)
	db, err := zova.Open(filepath.Join(t.TempDir(), "excerpt.zova"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := app.New(db)
	add := func(kind model.Kind, in app.CreateInput) model.Entry {
		t.Helper()
		r, err := s.Add(ctx, cwd, kind, in)
		if err != nil {
			t.Fatal(err)
		}
		return r.Entry
	}
	short := add(model.Fact, app.CreateInput{Title: "Short", Body: "Kept\nas written."})
	r, err := s.Recall(ctx, cwd, "")
	if err != nil || r.Facts[0].Body != short.Body || r.Truncated["bodies"] {
		t.Fatalf("short body: %+v %v", r, err)
	}

	long := strings.Repeat("ö", app.RecallBodyRunes+1)
	fact := add(model.Fact, app.CreateInput{Title: "Long", Body: long, RelatedFiles: []string{"a.go"}})
	pinned := add(model.Fact, app.CreateInput{Title: "Rule", Body: strings.Repeat("p", app.RecallPinnedRunes+1), Global: true, Tags: []string{model.PinnedTag}})
	writeWorkingFile(t, cwd, "a.go", "package a\n")
	if r, err = s.Recall(ctx, cwd, ""); err != nil || !r.Truncated["bodies"] {
		t.Fatalf("truncated=%v %v", r.Truncated, err)
	}
	want := strings.Repeat("ö", app.RecallBodyRunes-1) + "…"
	if r.Facts[0].ID != fact.ID || r.Facts[0].Body != want {
		t.Fatalf("fact body: %q", r.Facts[0].Body)
	}
	if got := r.ChangedFiles[0].Entries[0].Body; got != want {
		t.Fatalf("changed file body: %q", got)
	}
	if got := r.Global[0].Entry; got.ID != pinned.ID || bodyRunes(got) != app.RecallPinnedRunes {
		t.Fatalf("pinned body has %d runes", bodyRunes(got))
	}
	if full, err := s.Get(ctx, cwd, fact.ID); err != nil || full.Entry.Body != long {
		t.Fatalf("inspect does not return the full body: %v", err)
	}

	// Many entries: the bodies together stay within the budget, tasks and
	// decisions before facts, and every title is still listed.
	for i := range 50 {
		add(model.Decision, app.CreateInput{Title: fmt.Sprint("D", i), Body: long})
	}
	task := add(model.Task, app.CreateInput{Title: "T", Body: "small task"})
	if r, err = s.Recall(ctx, cwd, ""); err != nil {
		t.Fatal(err)
	}
	total := bodyRunes(r.Tasks...) + bodyRunes(r.Decisions...) + bodyRunes(r.Facts...) + bodyRunes(r.Global[0].Entry) + bodyRunes(r.ChangedFiles[0].Entries...)
	if total > app.RecallTextRunes || total < app.RecallTextRunes-app.RecallBodyRunes {
		t.Fatalf("bodies take %d runes, budget %d", total, app.RecallTextRunes)
	}
	if r.Tasks[0].Body != task.Body || r.Decisions[0].Body != want || r.Decisions[49].Body != "" || r.Decisions[49].Title == "" || r.Facts[0].Body != "" {
		t.Fatal("budget was not spent in recall order")
	}
}

// A peer reads this Elephant's entries only through its recall, so a source's
// recall keeps complete bodies.
func TestSourceRecallKeepsFullBodies(t *testing.T) {
	ctx := context.Background()
	db, err := zova.Open(filepath.Join(t.TempDir(), "source.zova"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := app.New(db)
	body := strings.Repeat("b", app.RecallBodyRunes+1)
	id := func() string { return uuid.NewV7().String() }
	now := time.Now().UTC()
	m := app.Message{ProtocolVersion: 1, MessageID: id(), SenderElephantID: id(), Project: app.ProjectRef{Identity: "github.com/test/repo", Name: "repo"}, Operation: "entry.send", Entry: &model.Entry{ID: id(), Kind: model.Fact, Title: "T", Body: body, Status: "active", ActorID: "a", CreatedAt: now, UpdatedAt: now}}
	if _, err = s.Receive(ctx, m); err != nil {
		t.Fatal(err)
	}
	r, err := s.RecallSource(ctx, m.Project, m.SenderElephantID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Facts) != 1 || r.Facts[0].Body != body || r.Truncated["bodies"] {
		t.Fatalf("source recall: %+v", r)
	}
}
