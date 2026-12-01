package store

import (
	"context"
	"encoding/json"
	"github.com/lib/pq"
	"time"
)

type Checkpoint struct {
	Rejected            int       `json:"rejected"`
	Basis               string    `json:"basis"`
	Venue               string    `json:"venue,omitempty"`
	ID                  int64     `json:"id,string"`
	Source              string    `json:"source"`
	Kind                string    `json:"path"`
	Selector            string    `json:"selector"`
	Mode                string    `json:"mode"`
	From                string    `json:"from"`
	To                  string    `json:"to"`
	Status              string    `json:"status"`
	Pages               int       `json:"pages"`
	Records             int64     `json:"records"`
	HasCursor           bool      `json:"has_cursor"`
	Attempts            int       `json:"attempts"`
	RunAfter            time.Time `json:"run_after"`
	LastError           string    `json:"last_error,omitempty"`
	BudgetBlocked       bool      `json:"budget_blocked,omitempty"`
	AwaitingPublication bool      `json:"awaiting_publication,omitempty"`
}

func (s *Store) Checkpoints(ctx context.Context, topic string, before int64, limit int, interrupted bool) ([]Checkpoint, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT j.id,c.source,c.path_kind,c.selector,coalesce(v.name,''),c.mode,c.window_from::text,
		c.window_to::text,j.status,c.pages,c.records,c.cursor_value<>'',j.attempts,
		CASE WHEN budget.blocked AND j.status='queued' THEN greatest(j.run_after,slot.available_at,((now() AT TIME ZONE 'UTC')::date+1)::timestamp AT TIME ZONE 'UTC')
		WHEN j.status='queued' AND slot.claim_id IS NULL AND NOT EXISTS (
			SELECT FROM reusable_crawl_pages h WHERE h.receiver=c.id)
			THEN greatest(j.run_after,slot.available_at) ELSE j.run_after END,
		CASE WHEN budget.blocked AND j.status='queued' AND j.last_error='' THEN '宽口检索今日额度已用完，次日自动续页' ELSE j.last_error END,
		c.basis,(SELECT count(*) FROM crawl_rejections WHERE checkpoint_id=c.id),budget.blocked AND j.status='queued' AND j.last_error='',j.awaiting_publication
		FROM jobs j JOIN crawl_checkpoints c ON j.checkpoint_id=c.id JOIN topics t ON c.topic_id=t.id
		JOIN source_slots slot ON slot.source=c.source
		CROSS JOIN LATERAL (SELECT c.source='crossref' AND c.path_kind='query' AND EXISTS(
			SELECT FROM query_allowances b JOIN query_requests u USING(topic_id,mode)
			WHERE b.topic_id=c.topic_id AND b.mode=c.mode AND u.day=(now() AT TIME ZONE 'UTC')::date AND u.calls>=b.daily_pages) blocked) budget
		LEFT JOIN venues v ON v.id=c.venue_id
		WHERE t.slug=$1 AND ($2::bigint=0 OR j.id<$2) AND (NOT $4 OR
			(`+interruptedJob+` AND EXISTS(
			SELECT FROM topic_sources s WHERE (s.topic_id,s.source,s.path_kind)=(c.topic_id,c.source,c.path_kind)
				AND s.enabled AND c.venue_id IS NOT DISTINCT FROM s.venue_id AND (s.selector=c.selector OR (s.path_kind='doi' AND s.selector='*')))))
		ORDER BY j.id DESC LIMIT $3`, topic, before, limit, interrupted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Checkpoint{}
	for rows.Next() {
		var c Checkpoint
		if err = rows.Scan(&c.ID, &c.Source, &c.Kind, &c.Selector, &c.Venue, &c.Mode, &c.From, &c.To, &c.Status, &c.Pages, &c.Records,
			&c.HasCursor, &c.Attempts, &c.RunAfter, &c.LastError, &c.Basis, &c.Rejected, &c.BudgetBlocked, &c.AwaitingPublication); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type Paper struct {
	Authors           []string        `json:"authors"`
	Identifiers       json.RawMessage `json:"identifiers"`
	Abstract          json.RawMessage `json:"abstract"`
	Track             string          `json:"track,omitempty"`
	Conflict          bool            `json:"has_field_conflict"`
	Changed           *time.Time      `json:"changed_at,omitempty"`
	ID                int64           `json:"id,string"`
	Title             string          `json:"title"`
	Venue             string          `json:"venue"`
	Published         string          `json:"published,omitempty"`
	CanonicalVenue    string          `json:"canonical_venue"`
	PublicationStatus string          `json:"publication_status"`
	PreprintDate      string          `json:"preprint_date,omitempty"`
	OnlineDate        string          `json:"online_date,omitempty"`
	PrintDate         string          `json:"print_date,omitempty"`
}

const paperColumns = `p.id,p.title,p.venue,p.published,coalesce(p.fields->>'track',''),p.has_field_conflict,p.changed_at,
 ARRAY(SELECT jsonb_array_elements_text(p.fields->'authors')),p.public_abstract,
 coalesce((SELECT jsonb_object_agg(id_type,id_value) FROM paper_identifiers WHERE paper_id=p.id),'{}'),
 p.canonical_venue,p.publication_status,coalesce(p.fields->>'preprint_date',''),coalesce(p.fields->>'online_date',''),coalesce(p.fields->>'print_date','')`

func (p *Paper) destinations() []any {
	return []any{&p.ID, &p.Title, &p.Venue, &p.Published, &p.Track, &p.Conflict, &p.Changed, pq.Array(&p.Authors), &p.Abstract, &p.Identifiers, &p.CanonicalVenue, &p.PublicationStatus, &p.PreprintDate, &p.OnlineDate, &p.PrintDate}
}
func (s *Store) Papers(ctx context.Context, topic string, before int64, limit int) ([]Paper, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+paperColumns+`
		FROM topic_memberships m JOIN topics t ON t.id=m.topic_id JOIN papers p ON p.id=m.paper_id
		WHERE t.slug=$1 AND ($2::bigint=0 OR (m.first_seen_at,m.paper_id) <
		  (SELECT first_seen_at,paper_id FROM topic_memberships WHERE topic_id=t.id AND paper_id=$2 UNION ALL SELECT seen_at,paper_id FROM paper_anchors WHERE topic_id=t.id AND paper_id=$2 LIMIT 1))
		ORDER BY m.first_seen_at DESC,m.paper_id DESC LIMIT $3`, topic, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Paper{}
	for rows.Next() {
		var p Paper
		if err = rows.Scan(p.destinations()...); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type Observation struct {
	Identifiers  json.RawMessage `json:"identifiers"`
	Authors      []string        `json:"authors"`
	Track        string          `json:"track,omitempty"`
	Abstract     string          `json:"abstract,omitempty"`
	License      string          `json:"license,omitempty"`
	Source       string          `json:"source"`
	Key          string          `json:"key"`
	URL          string          `json:"url"`
	Title        string          `json:"title"`
	Venue        string          `json:"venue"`
	Published    string          `json:"published,omitempty"`
	PreprintDate string          `json:"preprint_date,omitempty"`
	OnlineDate   string          `json:"online_date,omitempty"`
	PrintDate    string          `json:"print_date,omitempty"`
	Version      string          `json:"version,omitempty"`
	FetchedAt    time.Time       `json:"fetched_at"`
}
type Related struct {
	ID   int64  `json:"id,string"`
	Kind string `json:"kind"`
}
type Detail struct {
	Similar    []Related      `json:"similar"`
	Assessment map[string]any `json:"assessment"`
	Paper
	Observations []Observation `json:"observations"`
	Related      []Related     `json:"related"`
}

func (s *Store) Detail(ctx context.Context, topic string, id int64) (Detail, error) {
	d := Detail{Observations: []Observation{}, Related: []Related{}}
	err := s.DB.QueryRowContext(ctx, "SELECT "+paperColumns+" FROM papers p WHERE p.id=(SELECT coalesce(merged_into,id) FROM papers WHERE id=$1)", id).Scan(d.destinations()...)
	if err != nil {
		return d, err
	}
	id = d.ID
	rows, err := s.DB.QueryContext(ctx, `SELECT source,source_key,link,coalesce(fields->>'title',''),coalesce(fields->>'venue',''),
		coalesce(fields->>'published',''),coalesce(fields->>'preprint_date',''),coalesce(fields->>'online_date',''),coalesce(fields->>'print_date',''),version,fetched_at,ARRAY(SELECT jsonb_array_elements_text(fields->'authors')),coalesce(fields->>'track',''),CASE WHEN glean_public_license(fields->>'license') THEN coalesce(fields->>'abstract','') ELSE '' END,coalesce(fields->>'license',''),observed_ids
		FROM source_observations WHERE paper_id=$1 ORDER BY source_rank,source,fetched_at DESC,id DESC`, id)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var o Observation
		if err = rows.Scan(&o.Source, &o.Key, &o.URL, &o.Title, &o.Venue, &o.Published, &o.PreprintDate, &o.OnlineDate, &o.PrintDate, &o.Version, &o.FetchedAt, pq.Array(&o.Authors), &o.Track, &o.Abstract, &o.License, &o.Identifiers); err != nil {
			return d, err
		}
		d.Observations = append(d.Observations, o)
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	rels, err := s.DB.QueryContext(ctx, "SELECT other_id,kind FROM related_papers WHERE paper_id=$1 ORDER BY other_id,kind", id)
	if err != nil {
		return d, err
	}
	defer rels.Close()
	for rels.Next() {
		var r Related
		if err = rels.Scan(&r.ID, &r.Kind); err != nil {
			return d, err
		}
		d.Related = append(d.Related, r)
	}
	if err = rels.Err(); err != nil {
		return d, err
	}
	matches, err := s.DB.QueryContext(ctx, `SELECT p.id FROM papers p WHERE p.id<>$1 AND p.merged_into IS NULL
		AND $2<>'' AND lower(p.title)=lower($2) AND NOT EXISTS(SELECT FROM related_papers r WHERE r.paper_id=$1 AND r.other_id=p.id) ORDER BY p.id LIMIT 20`, id, d.Title)
	if err != nil {
		return d, err
	}
	defer matches.Close()
	d.Similar = []Related{}
	for matches.Next() {
		r := Related{Kind: "possible_same_title"}
		if err = matches.Scan(&r.ID); err != nil {
			return d, err
		}
		d.Similar = append(d.Similar, r)
	}
	if err = matches.Err(); err != nil {
		return d, err
	}
	d.Assessment, err = s.Assessment(ctx, topic, id)
	return d, err
}
