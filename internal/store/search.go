package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

type Filters struct {
	Since    string              `json:"since,omitempty"`
	Q        string              `json:"q,omitempty"`
	Sort     string              `json:"sort,omitempty"`
	Preset   string              `json:"preset,omitempty"`
	From     string              `json:"from,omitempty"`
	To       string              `json:"to,omitempty"`
	SeenFrom string              `json:"seen_from,omitempty"`
	SeenTo   string              `json:"seen_to,omitempty"`
	Include  map[string][]string `json:"include,omitempty"`
	Exclude  map[string][]string `json:"exclude,omitempty"`
}
type SearchRequest struct {
	Topic   string    `json:"topic"`
	Filters Filters   `json:"filters"`
	Marks   []Reading `json:"marks"`
	Limit   int       `json:"limit"`
	Cursor  string    `json:"cursor"`
}
type Hit struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	TitleZH   string     `json:"title_zh"`
	Venue     string     `json:"venue"`
	Track     string     `json:"track"`
	Published string     `json:"published"`
	Seen      time.Time  `json:"first_seen_at"`
	Changed   *time.Time `json:"changed_at"`
	Status    string     `json:"status"`
	Conflict  bool       `json:"conflict"`
	Sources   []string   `json:"sources"`
}
type SearchResult struct {
	Papers []Hit                     `json:"papers"`
	Total  int                       `json:"total"`
	Counts map[string]map[string]int `json:"counts"`
	Next   string                    `json:"next,omitempty"`
}

func (f Filters) validate() error {
	if f.Since != "" {
		if _, err := time.Parse(time.RFC3339Nano, f.Since); err != nil {
			return ErrInput
		}
	}
	if len(f.Q) > 2000 || !slices.Contains([]string{"", "published", "discovery", "changes"}, f.Sort) || !slices.Contains([]string{"", "effective", "all", "selected", "cards"}, f.Preset) {
		return ErrInput
	}
	for _, d := range []string{f.From, f.To, f.SeenFrom, f.SeenTo} {
		if d != "" {
			if _, err := time.Parse(time.DateOnly, d); err != nil {
				return ErrInput
			}
		}
	}
	if f.From != "" && f.To != "" && f.From > f.To || f.SeenFrom != "" && f.SeenTo != "" && f.SeenFrom > f.SeenTo {
		return ErrInput
	}
	for _, m := range []map[string][]string{f.Include, f.Exclude} {
		if len(m) > 30 {
			return ErrInput
		}
		for k, v := range m {
			if k == "" || strings.Contains(k, ":") || len(v) > 300 || len(k) > 80 {
				return ErrInput
			}
			for _, x := range v {
				if x == "" || len(x) > 500 {
					return ErrInput
				}
			}
		}
	}
	return nil
}

type queryParts struct {
	where []string
	args  []any
}

func (q *queryParts) arg(v any) string {
	q.args = append(q.args, v)
	return fmt.Sprintf("$%d", len(q.args))
}
func matches(r SearchRequest) (queryParts, error) {
	f := r.Filters
	var q queryParts
	if err := f.validate(); err != nil {
		return q, err
	}
	topic := r.Topic
	if topic == "" {
		topic = "llm-agent"
	}
	q.where = []string{"w.slug=" + q.arg(topic)}
	if f.Q != "" {
		v := q.arg(strings.TrimSpace(f.Q))
		q.where = append(q.where, "(search_tsv @@ plainto_tsquery('simple',"+v+") OR strpos(lower(title || ' ' || coalesce(review->>'title_zh','')),lower("+v+"))>0 OR EXISTS(SELECT FROM paper_identifiers i WHERE i.paper_id=w.paper_id AND lower(i.id_value)=lower("+v+")))")
	}
	if f.Preset == "selected" {
		q.where = append(q.where, "inclusion_status='正式纳入'")
	} else if f.Preset == "cards" {
		q.where = append(q.where, "pending_card")
	} else if f.Preset != "all" && !slices.Contains(f.Include["status"], "明确非主题") {
		q.where = append(q.where, "inclusion_status<>'明确非主题'")
	}
	if !slices.Contains(f.Include["reading"], "已隐藏") {
		q.where = append(q.where, "coalesce(marks.reading,'未读')<>'已隐藏'")
	}
	if f.Sort == "changes" {
		q.where = append(q.where, "changed_at IS NOT NULL")
	}
	if f.From != "" {
		q.where = append(q.where, "published<>'' AND rpad(published,10,'9')>="+q.arg(f.From))
	}
	if f.To != "" {
		q.where = append(q.where, "published<>'' AND published<="+q.arg(f.To))
	}
	if f.SeenFrom != "" {
		q.where = append(q.where, "first_seen_at>=("+q.arg(f.SeenFrom)+"::date::timestamp AT TIME ZONE 'UTC')")
	}
	if f.Since != "" {
		q.where = append(q.where, "first_seen_at>"+q.arg(f.Since)+"::timestamptz")
	}
	if f.SeenTo != "" {
		q.where = append(q.where, "first_seen_at<(("+q.arg(f.SeenTo)+"::date+1)::timestamp AT TIME ZONE 'UTC')")
	}
	return q, nil
}

const labelSource = ` FROM workbench_rows w
 LEFT JOIN marks ON marks.paper=w.paper_id::text
 CROSS JOIN LATERAL (SELECT array_remove(ARRAY[
 'status:'||w.inclusion_status,'publication:'||w.publication_status,'venue:'||coalesce(nullif(w.canonical_venue,''),'待核'),
 'scope:'||w.scope,'type:'||w.paper_type,'depth:'||w.depth,'track:'||w.track,'reading:'||coalesce(marks.reading,'未读'),
 CASE WHEN cardinality(w.sources)=1 THEN 'evidence:仅单源收录' END,CASE WHEN w.has_field_conflict THEN 'evidence:跨源信息待核' END
 ],NULL)||w.facet_tags||ARRAY(SELECT 'source:'||x FROM unnest(w.sources) x)
 ||ARRAY(SELECT 'tag:'||x FROM unnest(marks.tags) x)
 AS tags) labels `

func (s *Store) Search(ctx context.Context, r SearchRequest) (SearchResult, error) {
	out := SearchResult{Papers: []Hit{}, Counts: map[string]map[string]int{}}
	q, err := matches(r)
	if err != nil {
		return out, err
	}
	if r.Limit == 0 {
		r.Limit = 40
	}
	if r.Limit < 1 || r.Limit > 200 {
		return out, ErrInput
	}
	prefix, base, q, err := filterSQL(r, q)
	if err != nil {
		return out, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, prefix+"SELECT tag,count(*) FROM (SELECT unnest(array_append(labels.tags,'')) tag "+base+") x GROUP BY tag", q.args...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var tag string
		var n int
		if err = rows.Scan(&tag, &n); err != nil {
			rows.Close()
			return out, err
		}
		if tag == "" {
			out.Total = n
			continue
		}
		k, v, _ := strings.Cut(tag, ":")
		if out.Counts[k] == nil {
			out.Counts[k] = map[string]int{}
		}
		out.Counts[k][v] = n
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	order := "w.published"
	if r.Filters.Sort == "discovery" {
		order = "to_char(w.first_seen_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS.US')"
	} else if r.Filters.Sort == "changes" {
		order = "to_char(w.changed_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS.US')"
	}
	if r.Cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(r.Cursor)
		var key [2]string
		if e != nil || json.Unmarshal(b, &key) != nil {
			return out, ErrInput
		}
		id, e := strconv.ParseInt(key[1], 10, 64)
		if e != nil || id < 1 {
			return out, ErrInput
		}
		base += " AND (" + order + ",w.paper_id)<(" + q.arg(key[0]) + "," + q.arg(id) + ")"
	}
	rows, err = tx.QueryContext(ctx, prefix+"SELECT w.paper_id::text,w.title,coalesce(w.review->>'title_zh',''),w.canonical_venue,w.track,w.published,w.first_seen_at,w.changed_at,w.inclusion_status,w.has_field_conflict,w.sources,"+order+base+" ORDER BY "+order+" DESC,w.paper_id DESC LIMIT "+q.arg(r.Limit+1), q.args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last [2]string
	for rows.Next() {
		var p Hit
		var key string
		if err = rows.Scan(&p.ID, &p.Title, &p.TitleZH, &p.Venue, &p.Track, &p.Published, &p.Seen, &p.Changed, &p.Status, &p.Conflict, pq.Array(&p.Sources), &key); err != nil {
			return out, err
		}
		if len(out.Papers) == r.Limit {
			b, _ := json.Marshal(last)
			out.Next = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		out.Papers = append(out.Papers, p)
		last = [2]string{key, p.ID}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func filterSQL(r SearchRequest, q queryParts) (string, string, queryParts, error) {
	if r.Marks == nil {
		r.Marks = []Reading{}
	}
	raw, err := json.Marshal(r.Marks)
	if err != nil {
		return "", "", q, err
	}
	prefix := "WITH marks AS (SELECT DISTINCT ON(paper) paper,reading,tags FROM jsonb_to_recordset(" + q.arg(string(raw)) + "::jsonb) m(paper text,reading text,tags text[],updated timestamptz) ORDER BY paper,updated DESC) "
	for _, selection := range []struct {
		m       map[string][]string
		exclude bool
	}{{r.Filters.Include, false}, {r.Filters.Exclude, true}} {
		for key, values := range selection.m {
			if len(values) == 0 {
				continue
			}
			tags := make([]string, 0, len(values))
			for _, v := range values {
				tags = append(tags, key+":"+v)
			}
			var cond string
			switch key {
			case "venue", "type", "track", "status", "scope", "depth", "publication", "reading":
				column := map[string]string{"venue": "coalesce(nullif(w.canonical_venue,''),'待核')", "status": "w.inclusion_status", "publication": "w.publication_status", "type": "w.paper_type", "scope": "w.scope", "depth": "w.depth", "track": "w.track", "reading": "coalesce(marks.reading,'未读')"}[key]
				cond = column + "=ANY(" + q.arg(pq.Array(values)) + "::text[])"
			case "source":
				cond = "w.sources && " + q.arg(pq.Array(values)) + "::text[]"
			case "tag":
				cond = "coalesce(marks.tags,'{}') && " + q.arg(pq.Array(values)) + "::text[]"
			case "evidence":
				cond = "labels.tags && " + q.arg(pq.Array(tags)) + "::text[]"
			default:
				cond = "w.facet_tags && " + q.arg(pq.Array(tags)) + "::text[]"
			}
			if selection.exclude {
				cond = "NOT (" + cond + ")"
			}
			q.where = append(q.where, cond)
		}
	}
	base := labelSource + " WHERE " + strings.Join(q.where, " AND ")
	return prefix, base, q, nil
}
