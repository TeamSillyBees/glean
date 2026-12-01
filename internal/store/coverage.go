package store

import (
	"context"
	"encoding/json"
)

type Coverage struct {
	Source              string          `json:"source"`
	Venue               string          `json:"venue"`
	Path                string          `json:"path"`
	Basis               string          `json:"basis"`
	Completed           int             `json:"completed"`
	Empty               int             `json:"empty"`
	Queued              int             `json:"queued"`
	Running             int             `json:"running"`
	Interrupted         int             `json:"interrupted"`
	AwaitingPublication int             `json:"awaiting_publication"`
	Periods             json.RawMessage `json:"periods"`
}

const interruptedJob = `(j.status IN ('paused','failed') OR (j.status='queued' AND j.last_error<>'' AND NOT j.awaiting_publication))`

func (s *Store) Coverage(ctx context.Context, topic string) ([]Coverage, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH summary AS (
		SELECT s.source,coalesce(v.name,'') venue,s.path_kind,coalesce(c.basis,s.update_clock) basis,
			count(*) FILTER (WHERE j.status='done') completed,
			count(*) FILTER (WHERE j.status='done' AND c.records=0) empty,
			count(*) FILTER (WHERE j.status='queued' AND j.last_error='' AND NOT j.awaiting_publication) queued,
			count(*) FILTER (WHERE j.status='running') running,
			count(*) FILTER (WHERE `+interruptedJob+`) interrupted,
			count(*) FILTER (WHERE j.awaiting_publication) awaiting_publication,
			range_agg(daterange(c.window_from,c.window_to,'[]')) FILTER (WHERE j.status='done') finished
		FROM topic_sources s JOIN topics t ON t.id=s.topic_id LEFT JOIN venues v ON v.id=s.venue_id
		LEFT JOIN crawl_checkpoints c ON (c.topic_id,c.source,c.path_kind)=(s.topic_id,s.source,s.path_kind)
			AND (s.selector=c.selector OR (s.path_kind='doi' AND s.selector='*')) AND c.venue_id IS NOT DISTINCT FROM s.venue_id
		LEFT JOIN jobs j ON j.checkpoint_id=c.id WHERE t.slug=$1 AND s.enabled
		GROUP BY s.source,v.name,s.path_kind,coalesce(c.basis,s.update_clock))
	SELECT source,venue,path_kind,basis,completed,empty,queued,running,interrupted,awaiting_publication,
		coalesce((SELECT jsonb_agg(jsonb_build_object('from',lower(p),'to',upper(p)-1) ORDER BY lower(p)) FROM unnest(finished) p),'[]')
	FROM summary ORDER BY source,venue,path_kind,basis`, topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Coverage{}
	for rows.Next() {
		var c Coverage
		if err = rows.Scan(&c.Source, &c.Venue, &c.Path, &c.Basis, &c.Completed, &c.Empty, &c.Queued, &c.Running, &c.Interrupted, &c.AwaitingPublication, &c.Periods); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
