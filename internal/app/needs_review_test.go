package app_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage"
	"elephant/internal/storage/zova"
)

// Recall and a new checkpoint name the unfinished entries that probably no
// longer hold, worst first, so an agent confirms or closes them.
func TestRecallAndCheckpointListEntriesToReview(t *testing.T) {
	ctx := context.Background()
	cwd := checkpointRepo(t)
	for _, f := range []string{"a.go", "b.go", "gone.go", "evidence.go"} {
		writeCommit(t, cwd, f, "1")
	}
	db, err := zova.Open(filepath.Join(t.TempDir(), "review.zova"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := app.New(db)
	status, err := s.Status(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	const day = 24 * time.Hour
	add := func(kind model.Kind, title string, age time.Duration, files ...string) model.Entry {
		t.Helper()
		r, err := s.Add(ctx, cwd, kind, app.CreateInput{Title: title, Body: "b", RelatedFiles: files})
		if err != nil {
			t.Fatal(err)
		}
		r.Entry.UpdatedAt = r.Entry.UpdatedAt.Add(-age)
		if err = db.Transact(ctx, func(tx storage.Tx) error { return tx.Put(status.Project, r.Entry) }); err != nil {
			t.Fatal(err)
		}
		return r.Entry
	}
	add(model.Fact, "fresh fact", 0, "a.go")
	add(model.Fact, "written with its own commit", 20*time.Hour, "a.go")
	add(model.Decision, "decision on a changed file", 80*day, "a.go")
	add(model.Task, "recent task", 29*day)
	add(model.Fact, "recent fact", 89*day)
	add(model.Fact, "unchanged file", 0, "b.go")

	missing := add(model.Decision, "missing", 0, "gone.go")
	evidence := add(model.Fact, "evidence", 0)
	if _, err = s.AddEvidence(ctx, cwd, evidence.ID, "evidence.go", 0); err != nil {
		t.Fatal(err)
	}
	changed := add(model.Fact, "changed", 2*day, "a.go")
	oldTask := add(model.Task, "old task", 31*day)
	oldFact := add(model.Fact, "old fact", 91*day)
	done := add(model.Task, "done", 31*day, "gone.go")
	if _, err = s.Update(ctx, cwd, model.Task, done.ID, app.UpdateInput{Status: ptr("done")}); err != nil {
		t.Fatal(err)
	}
	writeWorkingFile(t, cwd, "evidence.go", "2")
	writeCommit(t, cwd, "a.go", "2")
	if err = os.Remove(filepath.Join(cwd, "gone.go")); err != nil {
		t.Fatal(err)
	}

	r, err := s.Recall(ctx, cwd, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ id, reason string }{
		{missing.ID, "gone.go no longer exists"},
		{evidence.ID, "evidence.go"},
		{changed.ID, "a.go changed"},
		{oldFact.ID, "not updated for 91 days"},
		{oldTask.ID, "not updated for 31 days"},
	}
	if len(r.NeedsReview) != len(want) {
		t.Fatalf("needs_review: %+v", r.NeedsReview)
	}
	for i, w := range want {
		if got := r.NeedsReview[i]; got.EntryID != w.id || got.Title == "" || !strings.Contains(got.Reason, w.reason) {
			t.Errorf("needs_review[%d] = %+v, want %+v", i, got, w)
		}
	}

	checkpoint, err := s.AddCheckpoint(ctx, cwd, app.CheckpointInput{Summary: "done for today"})
	if err != nil || !slices.Equal(checkpoint.NeedsReview, r.NeedsReview) {
		t.Fatalf("checkpoint needs_review: %+v %v", checkpoint.NeedsReview, err)
	}

	// An update that changes nothing confirms the entry.
	if _, err = s.Update(ctx, cwd, model.Fact, changed.ID, app.UpdateInput{}); err != nil {
		t.Fatal(err)
	}
	for range app.RecallReviewLimit {
		add(model.Task, "more", 40*day)
	}
	if r, err = s.Recall(ctx, cwd, ""); err != nil {
		t.Fatal(err)
	}
	if len(r.NeedsReview) != app.RecallReviewLimit || !r.Truncated["needs_review"] {
		t.Fatalf("needs_review not bounded: %d, truncated=%v", len(r.NeedsReview), r.Truncated)
	}
	if slices.ContainsFunc(r.NeedsReview, func(c app.ReviewCandidate) bool { return c.EntryID == changed.ID }) {
		t.Fatal("confirmed fact is still listed")
	}
	if r.Checkpoint.NeedsReview != nil {
		t.Fatal("latest_checkpoint repeats the list")
	}
}
