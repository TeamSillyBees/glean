package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/collect"
)

type Reference struct {
	Key      string              `json:"key"`
	Title    string              `json:"title"`
	Venue    string              `json:"venue"`
	Year     int                 `json:"year"`
	Link     string              `json:"url"`
	IDs      map[string]string   `json:"ids"`
	Expected map[string][]string `json:"expected"`
	Reason   string              `json:"reason"`
}
type RefSet struct {
	ID     int64  `json:"id,string"`
	Name   string `json:"name"`
	Origin string `json:"origin"`
	Items  int    `json:"items"`
}

type archive struct {
	name          string
	count, shards int
}

var archives = map[string]archive{
	DefaultTopic:        {"LLM / Agent 历史书目 · 8ddb861", 4059, 5},
	"biomed-ai":         {"生物医学 AI 历史书目 · 8ddb861", 31399, 32},
	"biomed-worldmodel": {"生物医学世界模型历史书目 · 8ddb861", 4037, 5},
}

const publicationEligibilityKey = "publication_eligibility"

// Keys are the current comparison fields. Values name the original shard columns.
var archivedFields = map[string]map[string]string{
	DefaultTopic: {
		"dir": "relation_direction", "task": "technical_tasks", "llm_role": "llm_role", "medical": "medical_flag",
		"topic_status": "topic_status", publicationEligibilityKey: publicationEligibilityKey,
	},
	"biomed-ai": {
		"biomedical_domains": "biomedical_domains", "ai_methods": "ai_methods", "technical_tasks": "technical_tasks", "ai_leadership": "ai_leadership",
		"collection": "collection", "topic_status": "topic_status", "display_scope": "display_scope", "paper_type": "paper_type",
	},
	"biomed-worldmodel": {
		"roles": "display_roles", "scale": "display_scale", "tasks": "display_tasks",
		"inclusion_status": "inclusion_status", "scope_decision": "scope_decision",
	},
}

var ErrBaseline = errors.New("无法读取提交 8ddb861 中该主题的完整历史分片")

var (
	epmcArticle = regexp.MustCompile(`(?i)^article/([a-z]+)/([a-z0-9_-]+)$`)
	rxivContent = regexp.MustCompile(`(?i)^content/(10\.[0-9]{4,9}/[a-z0-9._-]+?)(?:v[1-9][0-9]*)?(?:\.(?:full(?:\.pdf)?|abstract))?$`)
)

func identity(r *Reference) {
	if r.IDs == nil {
		r.IDs = map[string]string{}
	}
	if r.Expected == nil {
		r.Expected = map[string][]string{}
	}
	u, err := url.Parse(r.Link)
	if err == nil {
		p := strings.Trim(u.Path, "/")
		switch strings.ToLower(u.Hostname()) {
		case "doi.org", "dx.doi.org":
			r.IDs["doi"] = p
		case "aclanthology.org":
			r.IDs["acl"] = strings.TrimSuffix(p, ".pdf")
		case "openreview.net":
			r.IDs["openreview"] = u.Query().Get("id")
		case "arxiv.org":
			r.IDs["arxiv"] = strings.TrimPrefix(p, "abs/")
		case "pubmed.ncbi.nlm.nih.gov":
			r.IDs["pmid"] = p
		case "pmc.ncbi.nlm.nih.gov":
			r.IDs["pmcid"] = path.Base(p)
		case "europepmc.org", "www.europepmc.org":
			if m := epmcArticle.FindStringSubmatch(p); m != nil {
				for _, id := range collect.EuropePMCIDs(m[1], m[2]) {
					r.IDs[id.Type] = id.Value
				}
			}
		case "biorxiv.org", "www.biorxiv.org", "medrxiv.org", "www.medrxiv.org":
			// A journal citation can link to its earlier preprint. Keep the explicit publication DOI.
			if m := rxivContent.FindStringSubmatch(p); m != nil && strings.TrimSpace(r.IDs["doi"]) == "" {
				r.IDs["doi"] = m[1]
			}
		case "dblp.org":
			r.IDs["dblp"] = strings.TrimSuffix(strings.TrimPrefix(p, "rec/"), ".html")
		}
	}
	if d := r.IDs["doi"]; d != "" {
		r.IDs["doi"] = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "https://doi.org/"))
	}
	if a := r.IDs["arxiv"]; a != "" {
		a = strings.TrimPrefix(strings.ToLower(a), "arxiv:")
		if i := strings.LastIndex(a, "v"); i > 0 {
			if _, e := strconv.Atoi(a[i+1:]); e == nil {
				a = a[:i]
			}
		}
		r.IDs["arxiv"] = a
	}
	if r.IDs["doi"] != "" && !strings.HasPrefix(r.IDs["doi"], "10.48550/arxiv.") {
		delete(r.IDs, "arxiv")
	}
	for k, v := range r.IDs {
		if strings.TrimSpace(v) == "" {
			delete(r.IDs, k)
		}
	}
}
func Historical(ctx context.Context, topic string) ([]Reference, error) {
	spec, ok := archives[topic]
	if !ok {
		return nil, ErrInput
	}
	out := make([]Reference, 0, spec.count)
	for i := 1; i <= spec.shards; i++ {
		name := fmt.Sprintf("8ddb861:data/baselines/%s.%03d.ndjson.gz", topic, i)
		b, err := exec.CommandContext(ctx, "git", "show", name).Output()
		if err != nil {
			return nil, ErrBaseline
		}
		gz, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, ErrBaseline
		}
		scanner := bufio.NewScanner(gz)
		scanner.Buffer(make([]byte, 65536), 4<<20)
		for scanner.Scan() {
			var v struct {
				Topic, OriginalID, Title, Venue, URL, DOI, ArxivID string
				Year                                               int
				Dimensions                                         map[string][]string
				Raw                                                struct {
					ISSNs         []string `json:"journal_issns"`
					VerifiedISSNs []string `json:"journal_issns_verified"`
					Eligibility   struct {
						Passes json.RawMessage `json:"venue_passes_threshold"`
					} `json:"eligibility_components"`
				}
			}
			if json.Unmarshal(scanner.Bytes(), &v) != nil || v.OriginalID == "" || v.Topic != topic {
				gz.Close()
				return nil, ErrBaseline
			}
			e := historicalExpected(topic, v.Dimensions)
			if topic == "biomed-ai" && string(v.Raw.Eligibility.Passes) == "false" {
				e["venue_passes_threshold"] = []string{"false"}
			}
			ids := map[string]string{"doi": v.DOI, "arxiv": v.ArxivID}
			for _, issn := range append(v.Raw.VerifiedISSNs, v.Raw.ISSNs...) {
				if issn = strings.TrimSpace(issn); issn != "" {
					ids["issn"] = issn
					break
				}
			}
			out = append(out, Reference{Key: v.OriginalID, Title: v.Title, Venue: v.Venue, Link: v.URL, Year: v.Year, IDs: ids, Expected: e, Reason: "历史主题书目"})
		}
		err = scanner.Err()
		gz.Close()
		if err != nil {
			return nil, ErrBaseline
		}
	}
	if len(out) != spec.count {
		return nil, ErrBaseline
	}
	return out, nil
}

func historicalExpected(topic string, d map[string][]string) map[string][]string {
	e := map[string][]string{}
	for k, old := range archivedFields[topic] {
		if len(d[old]) > 0 {
			e[k] = d[old]
		}
	}
	return e
}

// A row can bridge two earlier citations. Keep every confirmed identifier so the
// report can still find a paper when its DOI is missing from a particular index.
func distinctReferences(items []Reference) ([]Reference, error) {
	owner := map[string]int{}
	roots := make([]int, len(items))
	keys := map[string]bool{}
	find := func(i int) int {
		for roots[i] != i {
			i = roots[i]
		}
		return i
	}
	for i := range items {
		r := &items[i]
		identity(r)
		roots[i] = i
		if r.Key == "" {
			r.Key = strconv.Itoa(i + 1)
		}
		if keys[r.Key] {
			return nil, ErrInput
		}
		keys[r.Key] = true
		names := make([]string, 0, len(r.IDs)+1)
		for k, v := range r.IDs {
			if k != "issn" {
				names = append(names, k+":"+v)
			}
		}
		if len(names) == 0 && r.Title == "" {
			return nil, ErrInput
		}
		if len(names) == 0 && r.Link != "" {
			names = append(names, "url:"+r.Link+" title:"+r.Title)
		}
		if len(names) == 0 {
			names = append(names, fmt.Sprintf("citation:%q/%d/%q/%q/%q", r.Title, r.Year, r.Venue, r.IDs["issn"], r.Reason))
		}
		for _, n := range names {
			if previous, ok := owner[n]; ok {
				from, to := find(i), find(previous)
				if from != to {
					roots[max(from, to)] = min(from, to)
				}
			} else {
				owner[n] = i
			}
		}
	}
	var out []Reference
	for i, r := range items {
		root := find(i)
		if i == root {
			continue
		}
		target := &items[root]
		for k, v := range r.IDs {
			if old := target.IDs[k]; old != "" && old != v {
				if k == "issn" {
					continue
				}
				return nil, ErrInput
			}
			target.IDs[k] = v
		}
		for k, values := range r.Expected {
			if len(target.Expected[k]) == 0 {
				target.Expected[k] = values
			}
		}
		if target.Title == "" {
			target.Title = r.Title
		}
		if target.Link == "" {
			target.Link = r.Link
		}
		if target.Venue == "" {
			target.Venue = r.Venue
		}
		if target.Year == 0 {
			target.Year = r.Year
		}
	}
	for i, r := range items {
		if roots[i] == i {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *Store) LoadReferences(ctx context.Context, topic, name, origin string, items []Reference) (RefSet, error) {
	var set RefSet
	if strings.TrimSpace(name) == "" || len(name) > 256 || len(items) == 0 || (len(items) > 20000 && (origin != "8ddb861" || len(items) != archives[topic].count)) {
		return set, ErrInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return set, err
	}
	defer tx.Rollback()
	set = RefSet{ID: s.IDs.Generate().Int64(), Name: name, Origin: origin}
	err = tx.QueryRowContext(ctx, `INSERT INTO reference_sets(id,topic_id,name,origin,archive_ids_loaded)
		SELECT $1,id,$2,$3,$3='8ddb861' FROM topics WHERE slug=$4 ON CONFLICT DO NOTHING RETURNING id`, set.ID, name, origin, topic).Scan(&set.ID)
	if errors.Is(err, sql.ErrNoRows) && origin == "8ddb861" {
		var loaded bool
		err = tx.QueryRowContext(ctx, `SELECT s.id,s.archive_ids_loaded,(SELECT count(*) FROM reference_items i WHERE i.set_id=s.id)
			FROM reference_sets s JOIN topics t ON t.id=s.topic_id WHERE t.slug=$3 AND s.name=$1 AND s.origin=$2 FOR UPDATE OF s`,
			name, origin, topic).Scan(&set.ID, &loaded, &set.Items)
		if err != nil {
			return set, err
		}
		if set.Items != archives[topic].count {
			return set, ErrBaseline
		}
		if !loaded {
			if err = restoreArchiveIDs(ctx, tx, set, items); err != nil {
				return set, err
			}
		}
		return set, tx.Commit()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return set, ErrInput
	}
	if err != nil {
		return set, err
	}
	unique, err := distinctReferences(items)
	if err != nil {
		return set, err
	}
	if origin == "8ddb861" && len(unique) != archives[topic].count {
		return set, ErrBaseline
	}
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("reference_items", "set_id", "item_key", "title", "venue", "year", "link", "ids", "expected", "reason"))
	if err != nil {
		return set, err
	}
	defer stmt.Close()
	for _, r := range unique {
		ids, _ := json.Marshal(r.IDs)
		expected, _ := json.Marshal(r.Expected)
		if _, err = stmt.ExecContext(ctx, set.ID, r.Key, r.Title, r.Venue, r.Year, r.Link, string(ids), string(expected), r.Reason); err != nil {
			return set, err
		}
	}
	if _, err = stmt.ExecContext(ctx); err != nil {
		return set, err
	}
	if err = stmt.Close(); err != nil {
		return set, err
	}
	set.Items = len(unique)
	return set, tx.Commit()
}

// Enrich sets imported by an earlier release in place. Their item keys, saved reports
// and history-crawl links continue to refer to the same bibliography.
func restoreArchiveIDs(ctx context.Context, tx *sql.Tx, set RefSet, items []Reference) error {
	items, err := distinctReferences(items)
	if err != nil || len(items) != set.Items {
		return ErrBaseline
	}
	byKey := make(map[string]map[string]string, len(items))
	for _, r := range items {
		byKey[r.Key] = r.IDs
	}
	b, err := json.Marshal(byKey)
	if err != nil {
		return err
	}
	var matched int
	err = tx.QueryRowContext(ctx, `WITH matches AS MATERIALIZED (
		SELECT i.item_key,i.ids||x.value ids,i.ids AS old FROM jsonb_each($2::jsonb) x
		JOIN reference_items i ON i.set_id=$1 AND i.item_key=x.key
	), updated AS (UPDATE reference_items i SET ids=m.ids FROM matches m
		WHERE i.set_id=$1 AND i.item_key=m.item_key AND m.old<>m.ids)
	SELECT count(*) FROM matches`, set.ID, string(b)).Scan(&matched)
	if err != nil {
		return err
	}
	if matched != set.Items {
		return ErrBaseline
	}
	_, err = tx.ExecContext(ctx, "UPDATE reference_sets SET archive_ids_loaded=true WHERE id=$1", set.ID)
	return err
}

func (s *Store) LoadHistorical(ctx context.Context, topic string) (RefSet, error) {
	spec, ok := archives[topic]
	if !ok {
		return RefSet{}, ErrInput
	}
	set := RefSet{Name: spec.name, Origin: "8ddb861"}
	err := s.DB.QueryRowContext(ctx, `SELECT r.id,count(i.item_key) FROM reference_sets r JOIN topics t ON t.id=r.topic_id
		JOIN reference_items i ON i.set_id=r.id WHERE t.slug=$1 AND r.name=$2 AND r.origin='8ddb861' AND r.archive_ids_loaded GROUP BY r.id`, topic, spec.name).Scan(&set.ID, &set.Items)
	if err == nil {
		if set.Items != spec.count {
			return set, ErrBaseline
		}
		return set, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return set, err
	}
	rs, err := Historical(ctx, topic)
	if err != nil {
		return RefSet{}, err
	}
	return s.LoadReferences(ctx, topic, spec.name, "8ddb861", rs)
}
func (s *Store) Sets(ctx context.Context, topic string) ([]RefSet, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT s.id,s.name,s.origin,count(i.item_key) FROM reference_sets s JOIN topics t ON t.id=s.topic_id LEFT JOIN reference_items i ON i.set_id=s.id WHERE t.slug=$1 GROUP BY s.id ORDER BY s.id DESC", topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RefSet{}
	for rows.Next() {
		var s RefSet
		if err = rows.Scan(&s.ID, &s.Name, &s.Origin, &s.Items); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
func (s *Store) PlanHistory(ctx context.Context, slug string, setID int64) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var topic int64
	var start string
	if err = tx.QueryRowContext(ctx, `SELECT t.id,t.backfill_from::text FROM reference_sets r JOIN topics t ON t.id=r.topic_id WHERE r.id=$1 AND t.slug=$2`, setID, slug).Scan(&topic, &start); err != nil {
		return 0, err
	}
	window := s.newWindow(sql.NullInt64{}, collect.Scope{Source: "history", Kind: "reference", Selector: strconv.FormatInt(setID, 10), Mode: "backfill", Basis: "edition", From: start, To: start, TopicSince: start}, "")
	n, err := s.enqueueWindows(ctx, tx, topic, []plannedWindow{window})
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
func (s *Store) HistoryPage(ctx context.Context, j *Job) (collect.Page, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT item_key,title,venue,year,link,ids FROM reference_items WHERE set_id=$1 AND item_key>$2 ORDER BY item_key LIMIT 101`, j.Scope.Selector, j.Cursor)
	if err != nil {
		return collect.Page{}, err
	}
	defer rows.Close()
	var page collect.Page
	var last string
	for rows.Next() {
		if len(page.Records) == 100 {
			page.Next = last
			break
		}
		var k string
		var r collect.Record
		var y int
		var ids []byte
		if err = rows.Scan(&k, &r.Title, &r.Venue, &y, &r.URL, &ids); err != nil {
			return page, err
		}
		r.Key = j.Scope.Selector + "/" + k
		r.IDs = []collect.Identifier{{Type: "history", Value: r.Key}}
		if y > 0 {
			r.Published = strconv.Itoa(y)
		}
		var m map[string]string
		if err = json.Unmarshal(ids, &m); err != nil {
			return page, err
		}
		delete(m, "issn")
		for typ, v := range m {
			r.IDs = append(r.IDs, collect.Identifier{Type: typ, Value: v})
		}
		sort.Slice(r.IDs, func(i, j int) bool { return r.IDs[i].Type < r.IDs[j].Type })
		r.Raw, _ = json.Marshal(map[string]string{"reference": r.Key, "title": r.Title, "url": r.URL})
		page.Records = append(page.Records, r)
		last = k
	}
	return page, rows.Err()
}
