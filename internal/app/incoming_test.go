package app_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage/zova"
)

// Zova returns graph neighbors oldest first. A neighbor cap of 101 used to
// hide the newest links once a file or decision had more incoming edges than
// that, so busy files lost their newest history and superseded decisions
// looked unlinked.
func TestBusyNodesKeepNewestIncomingLinks(t *testing.T) {
	ctx := context.Background()
	cwd := checkpointRepo(t)
	if err := os.WriteFile(filepath.Join(cwd, "busy.go"), []byte("package busy\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := zova.Open(filepath.Join(t.TempDir(), "busy.zova"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := app.New(db)
	files := []string{"busy.go"}
	older, err := s.Add(ctx, cwd, model.Fact, app.CreateInput{Title: "Older", Body: "B", RelatedFiles: files})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := s.Add(ctx, cwd, model.Decision, app.CreateInput{Title: "Popular", Body: "B"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 102 {
		_, err = s.AddCheckpoint(ctx, cwd, app.CheckpointInput{
			Summary:      fmt.Sprintf("Checkpoint %d", i),
			RelatedFiles: files,
			Relations:    []app.RelationInput{{Type: "relates", EntryID: decision.Entry.ID}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	newer, err := s.Add(ctx, cwd, model.Fact, app.CreateInput{Title: "Newer", Body: "B", RelatedFiles: files})
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := s.Add(ctx, cwd, model.Decision, app.CreateInput{Title: "Replacement", Body: "B", Supersedes: decision.Entry.ID})
	if err != nil {
		t.Fatal(err)
	}

	history, err := s.History(ctx, cwd, "busy.go", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].ID != newer.Entry.ID || history[1].ID != older.Entry.ID {
		t.Fatalf("history = %+v, want newer then older fact", history)
	}

	packet, err := s.Recall(ctx, cwd, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(packet.ChangedFiles) != 1 || len(packet.ChangedFiles[0].Entries) != 2 || packet.ChangedFiles[0].Entries[0].ID != newer.Entry.ID {
		t.Fatalf("changed files = %+v, want busy.go with the newer fact first", packet.ChangedFiles)
	}
	if packet.Truncated["changed_files"] {
		t.Fatal("changed files reported truncated below the safety cap")
	}

	record, err := s.Get(ctx, cwd, decision.Entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Incoming) != 103 || record.IncomingTruncated {
		t.Fatalf("incoming = %d truncated=%v, want 103 untruncated", len(record.Incoming), record.IncomingTruncated)
	}
	found := false
	for _, r := range record.Incoming {
		found = found || (r.Type == "supersedes" && r.From == "entry:"+replacement.Entry.ID)
	}
	if !found {
		t.Fatal("superseded decision lost its newest incoming supersedes edge")
	}

	findings, err := s.Review(ctx, cwd, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Code == app.CodeSupersessionAnomaly {
			t.Fatalf("false supersession anomaly: %+v", f)
		}
	}
}
