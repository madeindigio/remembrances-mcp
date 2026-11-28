package mcp_tools

import (
	"fmt"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// Validation and mapping of the kb_* tool arguments to the storage queries.
// Pure functions, so they are unit tested without a store.

const (
	kbMaxSearchLimit = 100
	kbMaxListLimit   = 500
	kbMaxLinkLimit   = 100
	kbRelatedTopN    = 5
)

var (
	kbTagsModes   = []string{"any", "all"}
	kbSearchSorts = []string{"relevance", "updated", "created"}
	kbListSorts   = []string{"updated", "created", "path"}
	kbStatuses    = []string{kbmeta.StatusActive, kbmeta.StatusDraft, kbmeta.StatusOutdated, kbmeta.StatusSuperseded}
)

// kbDocPaths returns the canonical key of a caller path and the legacy keys
// to try or invalidate with it: the raw path when it differs, and the
// canonical path without ".md" (before v17, kb_add_document("notes/x") keyed
// the rows "notes/x" and wrote the file "notes/x.md").
func kbDocPaths(raw string) (canonical string, legacy []string, err error) {
	canonical, err = kbmeta.CanonicalPath(raw)
	if err != nil {
		return "", nil, err
	}
	add := func(p string) {
		if p == "" || p == canonical {
			return
		}
		for _, q := range legacy {
			if q == p {
				return
			}
		}
		legacy = append(legacy, p)
	}
	add(strings.TrimSpace(raw))
	if strings.HasSuffix(canonical, ".md") {
		add(strings.TrimSuffix(canonical, ".md"))
	}
	return canonical, legacy, nil
}

// kbChoice validates an enumerated argument. Empty means def.
func kbChoice(name, value, def string, valid []string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return def, nil
	}
	for _, ok := range valid {
		if v == ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("invalid %s %q: valid values are %s", name, value, strings.Join(valid, ", "))
}

// kbDateArg parses an optional date argument. With endOfDay, a bare
// YYYY-MM-DD means the end of that day (an inclusive upper bound).
func kbDateArg(name, value string, endOfDay bool) (*time.Time, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil, nil
	}
	t, err := kbmeta.ParseDate(v)
	if err != nil {
		return nil, fmt.Errorf("invalid %s %q: valid formats are RFC3339 (2026-01-31T15:04:05Z) and YYYY-MM-DD", name, value)
	}
	if endOfDay {
		if _, dateErr := time.Parse(time.DateOnly, v); dateErr == nil {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
	}
	return &t, nil
}

// kbDateRange parses since/until and checks their order.
func kbDateRange(since, until string) (*time.Time, *time.Time, error) {
	s, err := kbDateArg("since", since, false)
	if err != nil {
		return nil, nil, err
	}
	u, err := kbDateArg("until", until, true)
	if err != nil {
		return nil, nil, err
	}
	if s != nil && u != nil && u.Before(*s) {
		return nil, nil, fmt.Errorf("invalid date range: until (%s) is before since (%s)", until, since)
	}
	return s, u, nil
}

// kbPathPrefix normalises a path_prefix: "/" separators, no leading "/" or
// "./", no ".." segment. A trailing "/" is kept ("notes/" does not match
// "notes-old.md").
func kbPathPrefix(p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	p = strings.TrimLeft(p, "/")
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path_prefix %q: it must stay inside the knowledge base", p)
		}
	}
	return p, nil
}

func kbLimit(name string, limit, max int) (int, error) {
	if limit < 0 {
		return 0, fmt.Errorf("invalid %s %d: it must be between 1 and %d", name, limit, max)
	}
	if limit > max {
		return max, nil
	}
	return limit, nil
}

// kbSearchQuery validates the kb_search_documents arguments and maps them to
// the storage query (without the embedding).
func kbSearchQuery(in SearchDocumentsInput, now time.Time) (storage.KBSearchQuery, error) {
	var q storage.KBSearchQuery
	if strings.TrimSpace(in.Query) == "" {
		return q, fmt.Errorf("query is required")
	}
	limit, err := kbLimit("limit", in.Limit, kbMaxSearchLimit)
	if err != nil {
		return q, err
	}
	if limit == 0 {
		limit = 10
	}
	mode, err := kbChoice("tags_mode", in.TagsMode, "any", kbTagsModes)
	if err != nil {
		return q, err
	}
	sort, err := kbChoice("sort", in.Sort, "relevance", kbSearchSorts)
	if err != nil {
		return q, err
	}
	prefix, err := kbPathPrefix(in.PathPrefix)
	if err != nil {
		return q, err
	}
	since, until, err := kbDateRange(in.Since, in.Until)
	if err != nil {
		return q, err
	}
	if in.RecencyHalfLifeDays < 0 {
		return q, fmt.Errorf("invalid recency_half_life_days %v: it must be a positive number of days", in.RecencyHalfLifeDays)
	}
	if in.RecencyHalfLifeDays > 0 && sort != "relevance" {
		return q, fmt.Errorf("recency_half_life_days applies to sort relevance only, not %q", sort)
	}
	group := true
	if in.GroupByDocument != nil {
		group = *in.GroupByDocument
	}
	return storage.KBSearchQuery{
		Limit:           limit,
		Tags:            kbmeta.NormalizeTags(in.Tags),
		TagsMode:        mode,
		PathPrefix:      prefix,
		Since:           since,
		Until:           until,
		Sort:            sort,
		HalfLifeDays:    in.RecencyHalfLifeDays,
		IncludeOutdated: in.IncludeOutdated,
		GroupByDocument: group,
		Now:             now,
	}, nil
}

// kbListQuery validates the kb_list_documents arguments.
func kbListQuery(in ListDocumentsInput, now time.Time) (storage.KBListQuery, error) {
	var q storage.KBListQuery
	limit, err := kbLimit("limit", in.Limit, kbMaxListLimit)
	if err != nil {
		return q, err
	}
	if limit == 0 {
		limit = 50
	}
	mode, err := kbChoice("tags_mode", in.TagsMode, "any", kbTagsModes)
	if err != nil {
		return q, err
	}
	sort, err := kbChoice("sort", in.Sort, "updated", kbListSorts)
	if err != nil {
		return q, err
	}
	prefix, err := kbPathPrefix(in.PathPrefix)
	if err != nil {
		return q, err
	}
	since, until, err := kbDateRange(in.Since, in.Until)
	if err != nil {
		return q, err
	}
	return storage.KBListQuery{
		Tags:            kbmeta.NormalizeTags(in.Tags),
		TagsMode:        mode,
		PathPrefix:      prefix,
		Since:           since,
		Until:           until,
		Sort:            sort,
		IncludeOutdated: in.IncludeOutdated,
		Limit:           limit,
		Now:             now,
	}, nil
}

// kbOptDate maps an optional date argument of a metadata update: nil leaves
// the field, "" clears it, anything else must parse.
func kbOptDate(name string, v *string) (**time.Time, error) {
	if v == nil {
		return nil, nil
	}
	var t *time.Time
	if strings.TrimSpace(*v) != "" {
		parsed, err := kbDateArg(name, *v, false)
		if err != nil {
			return nil, err
		}
		t = parsed
	}
	return &t, nil
}

func kbTrimmedPtr(v *string) *string {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(*v)
	return &s
}

// kbMetadataPatch validates a kb_update_document_metadata call and builds the
// storage patch. canonical is the stored path of the document (for slugs).
func kbMetadataPatch(in UpdateDocumentMetadataInput, canonical string) (storage.KBMetadataPatch, error) {
	var p storage.KBMetadataPatch
	if in.Status != nil {
		status, err := kbChoice("status", *in.Status, "", kbStatuses)
		if err != nil {
			return p, err
		}
		if status == "" {
			return p, fmt.Errorf("invalid status \"\": valid values are %s", strings.Join(kbStatuses, ", "))
		}
		p.Status = &status
	}
	validUntil, err := kbOptDate("valid_until", in.ValidUntil)
	if err != nil {
		return p, err
	}
	reviewBy, err := kbOptDate("review_by", in.ReviewBy)
	if err != nil {
		return p, err
	}
	p.ValidUntil, p.ReviewBy = validUntil, reviewBy
	p.Title = kbTrimmedPtr(in.Title)
	p.SupersededBy = kbTrimmedPtr(in.SupersededBy)
	p.Reason = kbTrimmedPtr(in.Reason)
	if in.Tags != nil {
		tags := kbmeta.NormalizeTags(*in.Tags)
		if tags == nil {
			tags = []string{}
		}
		p.Tags = &tags
	}
	if in.Aliases != nil {
		aliases := kbAliases(*in.Aliases)
		slugs := kbmeta.Slugs(canonical, aliases)
		p.Aliases = &aliases
		p.Slugs = &slugs
	}
	if p.Title == nil && p.Tags == nil && p.Aliases == nil && p.Status == nil &&
		p.SupersededBy == nil && p.ValidUntil == nil && p.ReviewBy == nil {
		return p, fmt.Errorf("nothing to update: give at least one of tags, aliases, title, status, superseded_by, valid_until, review_by")
	}
	if p.Reason != nil && p.Status == nil {
		return p, fmt.Errorf("reason is recorded with a status change: give status too")
	}
	return p, nil
}

// kbAliases trims and dedupes aliases, keeping order.
func kbAliases(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, a := range in {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

// kbMarkOutdatedPatch is the patch of kb_mark_outdated.
func kbMarkOutdatedPatch(in MarkOutdatedInput) storage.KBMetadataPatch {
	status := kbmeta.StatusOutdated
	var p storage.KBMetadataPatch
	if by := strings.TrimSpace(in.SupersededBy); by != "" {
		status = kbmeta.StatusSuperseded
		p.SupersededBy = &by
	}
	p.Status = &status
	if r := strings.TrimSpace(in.Reason); r != "" {
		p.Reason = &r
	}
	return p
}

// kbFrontMatterKeys maps a metadata patch to the front matter keys to set
// and remove in the file of a file-backed document
// (kbmeta.SetFrontMatterKeys). Only the keys the patch touches are listed:
// every other key keeps the value written in the file, including values
// Parse could not read. raw is the file as read.
func kbFrontMatterKeys(raw string, patch storage.KBMetadataPatch) (map[string]any, []string) {
	set := map[string]any{}
	var remove []string
	str := func(key, v string) {
		if v == "" {
			remove = append(remove, key)
		} else {
			set[key] = v
		}
	}
	list := func(key string, v []string) {
		if len(v) == 0 {
			remove = append(remove, key)
		} else {
			set[key] = v
		}
	}
	date := func(key string, v *time.Time) {
		if v == nil {
			remove = append(remove, key)
		} else {
			set[key] = v.UTC()
		}
	}
	p := kbmeta.Parse(raw)
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		// The first heading already gives this title: no key is needed.
		if title == kbmeta.Parse(p.Body).Title {
			title = ""
		}
		str("title", title)
	}
	if patch.Tags != nil {
		list("tags", *patch.Tags)
	}
	if patch.Aliases != nil {
		list("aliases", *patch.Aliases)
	}
	if patch.Status != nil {
		status := *patch.Status
		if status == kbmeta.StatusActive && p.Status == "" {
			status = "" // active is the default
		}
		str("status", status)
	}
	if patch.SupersededBy != nil {
		str("superseded_by", *patch.SupersededBy)
	}
	if patch.ValidUntil != nil {
		date("valid_until", *patch.ValidUntil)
	}
	if patch.ReviewBy != nil {
		date("review_by", *patch.ReviewBy)
	}
	return set, remove
}

// kbRevertPatch is the patch that undoes patch on the document cur (as
// stored before it): the fields patch touched get cur's values back, and the
// content hash too.
func kbRevertPatch(cur *storage.KBDoc, patch storage.KBMetadataPatch) storage.KBMetadataPatch {
	var r storage.KBMetadataPatch
	if patch.Title != nil {
		v := cur.Title
		r.Title = &v
	}
	if patch.Tags != nil {
		v := append([]string{}, cur.Tags...)
		r.Tags = &v
	}
	if patch.Aliases != nil || patch.Slugs != nil {
		a := append([]string{}, cur.Aliases...)
		sl := append([]string{}, cur.Slugs...)
		r.Aliases, r.Slugs = &a, &sl
	}
	if patch.Status != nil {
		v := cur.Status
		r.Status = &v
	}
	if patch.SupersededBy != nil {
		v := cur.SupersededBy
		r.SupersededBy = &v
	}
	if patch.ValidUntil != nil {
		v := cur.ValidUntil
		r.ValidUntil = &v
	}
	if patch.ReviewBy != nil {
		v := cur.ReviewBy
		r.ReviewBy = &v
	}
	if patch.ContentHash != nil {
		v := cur.ContentHash
		r.ContentHash = &v
	}
	return r
}
