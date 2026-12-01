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
	"sort"
	"strconv"
	"strings"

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

const historicalName = "LLM / Agent 历史书目 · 8ddb861"
const publicationEligibilityKey = "publication_eligibility"

var ErrBaseline = errors.New("无法读取提交 8ddb861 的五个 llm-agent 分片")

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
func Historical(ctx context.Context) ([]Reference, error) {
	out := make([]Reference, 0, 4059)
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("8ddb861:data/baselines/llm-agent.%03d.ndjson.gz", i)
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
				OriginalID, Title, Venue, URL, DOI, ArxivID string
				Year                                        int
				Dimensions                                  map[string][]string
			}
			if json.Unmarshal(scanner.Bytes(), &v) != nil || v.OriginalID == "" {
				gz.Close()
				return nil, ErrBaseline
			}
			e := map[string][]string{
				"dir":                     v.Dimensions["relation_direction"],
				"task":                    v.Dimensions["technical_tasks"],
				"medical":                 v.Dimensions["medical_flag"],
				"llm_role":                v.Dimensions["llm_role"],
				"topic_status":            v.Dimensions["topic_status"],
				publicationEligibilityKey: v.Dimensions[publicationEligibilityKey],
			}
			out = append(out, Reference{Key: v.OriginalID, Title: v.Title, Venue: v.Venue, Link: v.URL, Year: v.Year, IDs: map[string]string{"doi": v.DOI, "arxiv": v.ArxivID}, Expected: e, Reason: "历史强模型书目"})
		}
		err = scanner.Err()
		gz.Close()
		if err != nil {
			return nil, ErrBaseline
		}
	}
	if len(out) != 4059 {
		return nil, ErrBaseline
	}
	return out, nil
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
	if strings.TrimSpace(name) == "" || len(name) > 256 || len(items) == 0 || len(items) > 20000 {
		return set, ErrInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return set, err
	}
	defer tx.Rollback()
	set = RefSet{ID: s.IDs.Generate().Int64(), Name: name, Origin: origin}
	err = tx.QueryRowContext(ctx, `INSERT INTO reference_sets(id,topic_id,name,origin) SELECT $1,id,$2,$3 FROM topics WHERE slug=$4 ON CONFLICT DO NOTHING RETURNING id`, set.ID, name, origin, topic).Scan(&set.ID)
	if errors.Is(err, sql.ErrNoRows) && origin == "8ddb861" {
		err = tx.QueryRowContext(ctx, `SELECT s.id,count(i.item_key) FROM reference_sets s JOIN reference_items i ON i.set_id=s.id JOIN topics t ON t.id=s.topic_id WHERE t.slug=$3 AND s.name=$1 AND s.origin=$2 GROUP BY s.id`, name, origin, topic).Scan(&set.ID, &set.Items)
		if err != nil {
			return set, err
		}
		return set, tx.Commit()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return set, ErrInput
	}
	if err != nil {
		return set, err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO reference_items VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)")
	if err != nil {
		return set, err
	}
	defer stmt.Close()
	unique, err := distinctReferences(items)
	if err != nil {
		return set, err
	}
	for _, r := range unique {
		ids, _ := json.Marshal(r.IDs)
		expected, _ := json.Marshal(r.Expected)
		_, err = stmt.ExecContext(ctx, set.ID, r.Key, r.Title, r.Venue, r.Year, r.Link, string(ids), string(expected), r.Reason)
		if err != nil {
			return set, err
		}
		set.Items++
	}
	if origin == "8ddb861" && set.Items != 4059 {
		return set, ErrBaseline
	}
	return set, tx.Commit()
}
func (s *Store) LoadHistorical(ctx context.Context, topic string) (RefSet, error) {
	rs, err := Historical(ctx)
	if err != nil {
		return RefSet{}, err
	}
	return s.LoadReferences(ctx, topic, historicalName, "8ddb861", rs)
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
	yes, err := s.enqueue(ctx, tx, topic, sql.NullInt64{}, collect.Scope{Source: "history", Kind: "reference", Selector: strconv.FormatInt(setID, 10), Mode: "backfill", Basis: "edition", From: start, To: start, TopicSince: start}, "")
	if err != nil {
		return 0, err
	}
	n := 0
	if yes {
		n = 1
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
