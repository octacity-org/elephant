package zova

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	native "github.com/ata-sesli/zova/bindings/go"

	"elephant/internal/model"
	"elephant/internal/storage"
)

// escapeLike escapes SQL LIKE wildcards so text search is literal and bounded.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// closeMatch is the share of the best score that a match needs when it does
// not contain every query term. Weaker ones mostly share only common words.
const closeMatch = "0.5"

// Search returns entries matching a text query, best first. Entries where
// every term appears in the title or the body, or names a tag, come before
// close matches: entries with other forms of the words, or only some of them.
// Ties, and queries without text, sort newest first with ID tie-break; callers
// bound page size.
func (t *transaction) Search(p model.Project, q model.SearchQuery) ([]model.Entry, error) {
	name, err := table(p)
	if err != nil {
		return nil, err
	}
	if q.Kind != "" && q.Kind != model.Fact && q.Kind != model.Decision && q.Kind != model.Task {
		return nil, model.ErrInvalidKind
	}
	if q.Status != "" && !model.ValidStatus(q.Kind, q.Status) {
		return nil, model.ErrInvalidStatus
	}
	limit := q.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if q.Offset < 0 {
		return nil, model.ErrInvalidInput
	}
	filter := " WHERE 1=1"
	args := []any{}
	if q.Kind != "" {
		filter += " AND kind=?"
		args = append(args, string(q.Kind))
	}
	if q.Status != "" {
		filter += " AND status=?"
		args = append(args, q.Status)
	}
	if q.Actor != "" {
		filter += " AND actor_id=?"
		args = append(args, q.Actor)
	}
	if q.TargetVersion != "" {
		filter += " AND target_version=?"
		args = append(args, q.TargetVersion)
	}
	if q.UpdatedAfter != nil {
		filter += " AND updated_at>=?"
		args = append(args, stamp(*q.UpdatedAfter))
	}
	if q.UpdatedBefore != nil {
		filter += " AND updated_at<=?"
		args = append(args, stamp(*q.UpdatedBefore))
	}
	terms, err := model.SearchTerms(q.Query)
	if err != nil {
		return nil, err
	}
	sql := "SELECT " + columns + " FROM " + name + filter + " ORDER BY updated_at DESC,id DESC"
	if len(terms) > 0 {
		if err := t.indexText(p, name, terms); err != nil {
			return nil, err
		}
		phrases, every, words := []string{}, "1", []any{}
		for _, term := range terms {
			phrases = append(phrases, `"`+term+`"`)
			like := "%" + escapeLike(term) + "%"
			every += ` AND (title LIKE ? ESCAPE '\' OR body LIKE ? ESCAPE '\' OR id IN (SELECT tagged FROM temp.search_tags WHERE term=?))`
			words = append(words, like, like, strings.ToLower(term))
		}
		// A lower bm25 score is a better match. The weights belong to the
		// columns id, title, body and tags.
		sql = "WITH hits AS MATERIALIZED (SELECT id AS hit, bm25(search_text,0,4,1,4) AS score FROM temp.search_text WHERE search_text MATCH ?)," +
			" ranked AS MATERIALIZED (SELECT " + columns + ", " + every + " AS every_term, score FROM " + name + " LEFT JOIN hits ON hit=id" + filter + ")" +
			" SELECT " + columns + " FROM ranked WHERE every_term OR score<=" + closeMatch + "*(SELECT min(score) FROM ranked)" +
			" ORDER BY every_term DESC, score IS NULL, score, updated_at DESC, id DESC"
		args = slices.Concat([]any{strings.Join(phrases, " OR ")}, words, args)
	}
	sql += " LIMIT ? OFFSET ?"
	args = append(args, limit, q.Offset)
	rows, err := t.query(sql, args...)
	if err != nil {
		return nil, err
	}
	return decodeAll(rows)
}

func decodeAll(rows [][]*string) ([]model.Entry, error) {
	out := make([]model.Entry, 0, len(rows))
	for _, r := range rows {
		e, err := decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// checkpointFields are the text columns of the checkpoint index.
var checkpointFields = []string{"summary", "completed", "next", "commands", "failures"}

// matchMark precedes each matched word in a snippet, telling a field that
// matched from one that did not.
const matchMark = "\x01"

// SearchCheckpoints returns the checkpoints matching a text query, ranked and
// cut off like entries, with the passage of each field that matched. A
// checkpoint matched only by part of a word has no passage.
func (t *transaction) SearchCheckpoints(p model.Project, query string, limit int) ([]model.CheckpointMatch, error) {
	name, err := table(p)
	if err != nil {
		return nil, err
	}
	terms, err := model.SearchTerms(query)
	if err != nil || len(terms) == 0 {
		return nil, err
	}
	for _, sql := range []string{
		"DROP TABLE IF EXISTS temp.checkpoint_text",
		"CREATE VIRTUAL TABLE temp.checkpoint_text USING fts5(id UNINDEXED, " + strings.Join(checkpointFields, ", ") + ", tokenize='porter unicode61')",
	} {
		if _, err := t.query(sql); err != nil {
			return nil, err
		}
	}
	fields := "summary"
	for _, field := range checkpointFields[1:] {
		fields += ", (SELECT group_concat(value,'; ') FROM json_each(" + field + "))"
	}
	if _, err := t.query("INSERT INTO temp.checkpoint_text SELECT id, "+fields+" FROM checkpoints WHERE project_table=?", name); err != nil {
		return nil, err
	}
	phrases, every, args := []string{}, "1", []any{}
	for _, term := range terms {
		phrases = append(phrases, `"`+term+`"`)
		every += " AND (0"
		for _, field := range checkpointFields {
			every += " OR ifnull(" + field + `,'') LIKE ? ESCAPE '\'`
			args = append(args, "%"+escapeLike(term)+"%")
		}
		every += ")"
	}
	snippets, passages := "", ""
	for i, field := range checkpointFields {
		snippets += fmt.Sprintf(", snippet(checkpoint_text,%d,char(1),'','…',30) AS %s_match", i+1, field)
		passages += ", " + field + "_match"
	}
	rows, err := t.query("WITH hits AS MATERIALIZED (SELECT id AS hit, bm25(checkpoint_text,0,4,1,1,1,1) AS score"+snippets+" FROM temp.checkpoint_text WHERE checkpoint_text MATCH ?),"+
		" ranked AS MATERIALIZED (SELECT id AS found, "+every+" AS every_term, hits.* FROM temp.checkpoint_text LEFT JOIN hits ON hit=id)"+
		" SELECT id, created_at, end_commit, summary"+passages+" FROM ranked JOIN checkpoints ON id=found AND project_table=?"+
		" WHERE every_term OR score<="+closeMatch+"*(SELECT min(score) FROM ranked)"+
		" ORDER BY every_term DESC, score IS NULL, score, created_at DESC, id DESC LIMIT ?",
		slices.Concat([]any{strings.Join(phrases, " OR ")}, args, []any{name, limit})...)
	if err != nil {
		return nil, err
	}
	out := make([]model.CheckpointMatch, 0, len(rows))
	for _, r := range rows {
		created, err := parseTime(r[1])
		if err != nil {
			return nil, err
		}
		c := model.CheckpointMatch{ID: value(r[0]), CreatedAt: created, EndCommit: r[2], Summary: value(r[3])}
		for i, field := range checkpointFields {
			if text := value(r[4+i]); strings.Contains(text, matchMark) {
				c.Matches = append(c.Matches, model.CheckpointText{Field: field, Text: strings.ReplaceAll(text, matchMark, "")})
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// similarText is the share of an entry's own score that another entry needs
// to count as similar. Measured on stored entries, it keeps nearly all pairs
// that agents had linked and leaves out those sharing only common words.
const similarText = "0.08"

// Similar returns the entries whose title and body most resemble those of e,
// which must be stored in p. Superseded, retired and cancelled entries are
// left out.
func (t *transaction) Similar(p model.Project, e model.Entry, limit int) ([]model.Entry, error) {
	name, err := table(p)
	if err != nil {
		return nil, err
	}
	words := strings.FieldsFunc(strings.ToLower(e.Title+" "+e.Body), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 {
		return nil, nil
	}
	slices.Sort(words)
	words = slices.Compact(words)
	if err := t.indexText(p, name, nil); err != nil {
		return nil, err
	}
	rows, err := t.query("WITH hits AS MATERIALIZED (SELECT id AS hit, bm25(search_text,0,4,1,0) AS score FROM temp.search_text WHERE search_text MATCH ?)"+
		" SELECT "+columns+" FROM "+name+" JOIN hits ON hit=id"+
		" WHERE id<>? AND status NOT IN ('superseded','retired','cancelled') AND score<="+similarText+"*(SELECT score FROM hits WHERE hit=?)"+
		" ORDER BY score, updated_at DESC, id DESC LIMIT ?",
		`"`+strings.Join(words, `" OR "`)+`"`, e.ID, e.ID, limit)
	if err != nil {
		return nil, err
	}
	return decodeAll(rows)
}

// indexText builds the full-text index that ranks a search. It lives in temp
// tables that disappear with the connection: project tables are small enough
// to index per search, so nothing has to be stored or kept in sync. Later
// pages of the same search in this transaction reuse it.
func (t *transaction) indexText(p model.Project, name string, terms []string) error {
	key := name + "\x00" + strings.Join(terms, "\x00")
	if t.indexed == key {
		return nil
	}
	for _, sql := range []string{
		"DROP TABLE IF EXISTS temp.search_text",
		"DROP TABLE IF EXISTS temp.search_tags",
		"CREATE TABLE temp.search_tags(tagged TEXT, term TEXT, PRIMARY KEY(tagged,term)) WITHOUT ROWID",
		"CREATE VIRTUAL TABLE temp.search_text USING fts5(id UNINDEXED, title, body, tags, tokenize='porter unicode61')",
	} {
		if _, err := t.query(sql); err != nil {
			return err
		}
	}
	for _, term := range terms {
		ids, err := t.taggedIDs(p, term)
		if err != nil {
			return err
		}
		if _, err = t.query("INSERT OR IGNORE INTO temp.search_tags SELECT value,? FROM json_each(?)", strings.ToLower(term), ids); err != nil {
			return err
		}
	}
	if _, err := t.query("INSERT INTO temp.search_text SELECT id,title,body,(SELECT group_concat(term,' ') FROM temp.search_tags WHERE tagged=id) FROM " + name); err != nil {
		return err
	}
	t.indexed = key
	return nil
}

// taggedIDs returns a JSON array with the IDs of p's entries tagged term. A
// term that is not a valid tag name yields an empty array.
func (t *transaction) taggedIDs(p model.Project, term string) (string, error) {
	ids := []string{}
	if tags, err := model.NormalizeTags([]string{term}); err == nil {
		links, _, err := t.Incoming(model.TagNode(tags[0]))
		if err != nil {
			return "", err
		}
		for _, link := range links {
			if id, ok := strings.CutPrefix(link.From, model.EntryNode(p, "")); ok && link.Type == model.TagEdge {
				ids = append(ids, id)
			}
		}
	}
	data, err := json.Marshal(ids)
	return string(data), err
}

// Incoming lists edges pointing at a node, used for file history and reverse
// graph walks. Zova returns neighbors oldest first and cannot page them, so
// this reads up to storage.MaxIncoming edges and reports whether more exist.
func (t *transaction) Incoming(id string) ([]model.Relation, bool, error) {
	ns, err := t.db.GraphNeighbors(native.GraphNeighborsOptions{GraphName: graph, NodeID: id, Direction: native.GraphNeighborIncoming, Limit: storage.MaxIncoming + 1})
	var nativeErr *native.Error
	if errors.As(err, &nativeErr) && nativeErr.Status == native.StatusGraphNodeNotFound {
		// A file or entry node that was never linked has no incoming edges.
		return []model.Relation{}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", model.ErrStorage, err)
	}
	truncated := len(ns) > storage.MaxIncoming
	if truncated {
		ns = ns[:storage.MaxIncoming]
	}
	out := make([]model.Relation, 0, len(ns))
	for _, n := range ns {
		out = append(out, model.Relation{From: n.NodeID, Type: n.EdgeType, To: id})
	}
	return out, truncated, nil
}
