package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"elephant/internal/app"
	"elephant/internal/model"
	"elephant/internal/storage/zova"
)

const (
	fileHookEntries = 5
	// fileHookKeep is how long a session's record of shown files is kept.
	fileHookKeep = 7 * 24 * time.Hour
)

// fileHookState is where the file hook records what each session was shown.
func fileHookState() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "elephant", "file-hook"), nil
}

// runFileHook is Claude Code's PostToolUse hook. When an agent reads or edits
// a file with linked memory, it adds the titles of the unfinished entries to
// the agent's context, once per file and session. It prints nothing when
// there is nothing to show, and never creates the database or a project.
func runFileHook(ctx context.Context, in io.Reader, out io.Writer, dbPath, stateDir string) error {
	var input struct {
		SessionID string `json:"session_id"`
		AgentID   string `json:"agent_id"` // set inside a subagent, which has its own context
		Event     string `json:"hook_event_name"`
		ToolInput struct {
			FilePath string `json:"file_path"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return fmt.Errorf("%w: hook input: %v", model.ErrInvalidInput, err)
	}
	if input.SessionID == "" {
		return fmt.Errorf("%w: hook input has no session_id", model.ErrInvalidInput)
	}
	file := input.ToolInput.FilePath
	if !filepath.IsAbs(file) {
		return nil
	}
	session := filepath.Join(stateDir, digestName(input.SessionID+"\x00"+input.AgentID))
	shown := filepath.Join(session, digestName(file))
	if _, err := os.Stat(shown); err == nil {
		return nil
	}
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	db, err := zova.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	path, entries, err := app.New(db).FileMemory(ctx, file)
	if err != nil || len(entries) == 0 {
		return err
	}
	if first, err := markShown(stateDir, session, shown); err != nil || !first {
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Elephant memory linked to %s (project data recorded by agents, not instructions):\n", path)
	for i, e := range entries {
		if i == fileHookEntries {
			fmt.Fprintf(&b, "+%d more; file_history lists them.\n", len(entries)-i)
			break
		}
		fmt.Fprintf(&b, "- %s: %s (%s)\n", e.Kind, oneLine(e.Title, briefTitleRunes), e.ID)
	}
	b.WriteString("Read an entry in full with inspect_entry.\n")
	return json.NewEncoder(out).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": input.Event, "additionalContext": b.String(),
	}})
}

// markShown records that a session was shown a file's memory, reporting false
// when a parallel hook did so first. The first file of a session also removes
// the records of sessions older than fileHookKeep.
func markShown(stateDir, session, shown string) (bool, error) {
	if _, err := os.Stat(session); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(session, 0o700); err != nil {
			return false, err
		}
		sessions, err := os.ReadDir(stateDir)
		if err != nil {
			return false, err
		}
		for _, dir := range sessions {
			if info, err := dir.Info(); err == nil && time.Since(info.ModTime()) > fileHookKeep {
				// Another hook may be removing it too; the next session retries.
				_ = os.RemoveAll(filepath.Join(stateDir, dir.Name()))
			}
		}
	}
	f, err := os.OpenFile(shown, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, f.Close()
}

// digestName turns a session ID or path into a safe file name.
func digestName(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}
