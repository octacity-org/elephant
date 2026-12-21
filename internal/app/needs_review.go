package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gitrepo "elephant/internal/git"
	"elephant/internal/model"
)

// RecallReviewLimit bounds the entries listed for review, and
// reviewCommitLimit the commits searched for changes to linked files.
const (
	RecallReviewLimit = 10
	reviewCommitLimit = 500
)

// reviewGrace is how long after an entry's last update a commit to its linked
// files is still taken for the work the entry describes. Agents usually write
// an entry shortly before they commit.
const reviewGrace = 24 * time.Hour

// ReviewCandidate is an unfinished entry that may no longer hold. Updating
// the entry, even without changing a field, confirms it.
type ReviewCandidate struct {
	EntryID string     `json:"entry_id"`
	Kind    model.Kind `json:"kind"`
	Title   string     `json:"title"`
	Reason  string     `json:"reason"`
}

// needsReview picks the unfinished entries already read into r that probably
// need confirming: a linked file is gone, evidence changed, a linked file was
// committed after the entry was written, or the entry is older than the
// default review thresholds. The most certain reasons come first, and the
// oldest entries within each. A decision explains a choice, so a later edit
// to its files or its age alone does not list it.
func (r *RecallResult) needsReview(ctx context.Context, p model.Project, g gitrepo.Metadata) error {
	type candidate struct {
		ReviewCandidate
		rank    int
		updated time.Time
	}
	const (
		rankMissing = iota
		rankEvidence
		rankChanged
		rankOld
	)
	files := map[string][]string{}
	for _, rel := range r.Relations {
		if path, ok := strings.CutPrefix(rel.To, "file:"+p.ID+":"); ok {
			files[rel.From] = append(files[rel.From], path)
		}
	}
	evidence := map[string]EvidenceView{}
	for _, view := range r.Evidence {
		if _, ok := evidence[view.EntryID]; !ok && (view.State == model.EvidenceChanged || view.State == model.EvidenceMissing) {
			evidence[view.EntryID] = view
		}
	}
	now := time.Now().UTC()
	var oldest time.Time
	for _, group := range [][]model.Entry{r.Tasks, r.Facts} {
		for _, e := range group {
			if len(files[model.EntryNode(p, e.ID)]) > 0 && (oldest.IsZero() || e.UpdatedAt.Before(oldest)) {
				oldest = e.UpdatedAt
			}
		}
	}
	committed := map[string]time.Time{}
	if since := oldest.Add(reviewGrace); !oldest.IsZero() && since.Before(now) && g.Head != "" {
		var err error
		if committed, err = gitrepo.LastCommitted(ctx, g.Root, g.Head, since, reviewCommitLimit); err != nil {
			return err
		}
	}
	limits := defaultReviewOptions()
	reason := func(e model.Entry) (int, string) {
		linked := files[model.EntryNode(p, e.ID)]
		for _, path := range linked {
			if _, err := os.Stat(filepath.Join(g.Root, path)); os.IsNotExist(err) {
				return rankMissing, "linked file " + path + " no longer exists"
			}
		}
		if e.Kind == model.Decision {
			return 0, ""
		}
		if view, ok := evidence[e.ID]; ok {
			return rankEvidence, "evidence " + view.Path + ": " + view.Detail
		}
		for _, path := range linked {
			if at := committed[path]; at.After(e.UpdatedAt.Add(reviewGrace)) {
				return rankChanged, "linked file " + path + " changed on " + at.Format(time.DateOnly)
			}
		}
		days, limit := int(now.Sub(e.UpdatedAt)/(24*time.Hour)), limits.StaleTaskDays
		if e.Kind == model.Fact {
			limit = limits.UnverifiedFactDays
		}
		if days >= limit {
			return rankOld, fmt.Sprintf("not updated for %d days", days)
		}
		return 0, ""
	}
	var found []candidate
	for _, group := range [][]model.Entry{r.Tasks, r.Decisions, r.Facts} {
		for _, e := range group {
			if rank, why := reason(e); why != "" {
				found = append(found, candidate{ReviewCandidate{EntryID: e.ID, Kind: e.Kind, Title: e.Title, Reason: why}, rank, e.UpdatedAt})
			}
		}
	}
	slices.SortStableFunc(found, func(a, b candidate) int {
		if a.rank != b.rank {
			return a.rank - b.rank
		}
		return a.updated.Compare(b.updated)
	})
	if len(found) > RecallReviewLimit {
		r.Truncated["needs_review"] = true
		found = found[:RecallReviewLimit]
	}
	for _, c := range found {
		r.NeedsReview = append(r.NeedsReview, c.ReviewCandidate)
	}
	return nil
}
