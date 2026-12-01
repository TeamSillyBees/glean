package store

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

type cachedPage struct {
	ids    pq.Int64Array
	pages  int
	next   string
	digest []byte
}

// ReusePage gives the receiving checkpoint its own hits, progress and screening jobs.
// Partial pages and pages with rejected rows are always fetched independently.
func (s *Store) ReusePage(ctx context.Context, j *Job) (bool, error) {
	if j.cached.pages == 0 {
		return false, nil
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = lockClaim(ctx, tx, j); err != nil {
		return false, err
	}
	ids := j.cached.ids
	if _, err = tx.ExecContext(ctx, `INSERT INTO crawl_hits(checkpoint_id,observation_id)
		SELECT $1,unnest($2::bigint[]) ON CONFLICT DO NOTHING`, j.CheckpointID, ids); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO topic_memberships(topic_id,paper_id,discovery_mode)
		SELECT DISTINCT $1::bigint,paper_id,$2::text FROM source_observations WHERE id=ANY($3) AND paper_id IS NOT NULL
		ORDER BY paper_id ON CONFLICT DO NOTHING`, j.TopicID, j.Scope.Mode, ids); err != nil {
		return false, err
	}
	return true, finishPage(ctx, tx, j, j.cached.next, len(ids), j.cached.digest)
}
