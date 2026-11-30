package store

import (
	"context"
	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/collect"
)

// The OAI feed carries changes across arXiv. Only attach them to preprints this topic follows.
func (s *Store) TrackedPreprints(ctx context.Context, topic int64, p collect.Page) (collect.Page, error) {
	ids := make([]string, 0, len(p.Records))
	for _, r := range p.Records {
		ids = append(ids, r.Key)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT i.id_value FROM paper_identifiers i JOIN topic_memberships m USING(paper_id)
     WHERE m.topic_id=$1 AND i.id_type='arxiv' AND i.id_value=ANY($2)`, topic, pq.Array(ids))
	if err != nil {
		return p, err
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return p, err
		}
		known[id] = true
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	kept := p.Records[:0]
	for _, r := range p.Records {
		if known[r.Key] {
			kept = append(kept, r)
		}
	}
	p.Records = kept
	return p, nil
}
