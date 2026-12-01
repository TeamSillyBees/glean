package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/collect"
)

type Job struct {
	ID, CheckpointID, TopicID, ClaimID int64
	Attempts                           int
	Scope                              collect.Scope
	Cursor                             string
}

var (
	ErrLostClaim  = errors.New("任务已被暂停或重新领取")
	ErrJobState   = errors.New("任务不存在或当前状态不允许此操作")
	ErrPagination = errors.New("来源重复返回同一页或未推进游标")
)

// Claim leases both a page and its upstream slot. No DB transaction stays open during HTTP.
func (s *Store) Claim(ctx context.Context, mode string) (*Job, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var j Job
	err = tx.QueryRowContext(ctx, `SELECT j.id,c.id,c.topic_id,c.source,c.path_kind,c.selector,c.mode,
		c.window_from::text,c.window_to::text,c.topic_since::text,c.basis,c.cursor_value,j.attempts+1
		FROM jobs j JOIN crawl_checkpoints c ON c.id=j.checkpoint_id
		JOIN source_slots slot ON slot.source=c.source
		WHERE j.queue='crawl' AND ($1='' OR c.mode=$1) AND slot.available_at <= now()
		AND NOT (c.source='crossref' AND c.path_kind='query' AND EXISTS (
			SELECT FROM query_allowances b JOIN query_requests u USING(topic_id,mode)
			WHERE b.topic_id=c.topic_id AND b.mode=c.mode AND u.day=(now() AT TIME ZONE 'UTC')::date
			AND u.calls>=b.daily_pages))
		AND ((j.status='queued' AND j.run_after<=now()) OR (j.status='running' AND j.lease_until<=now()))
		ORDER BY (c.mode<>slot.last_mode) DESC,(c.cursor_value<>'') DESC,j.run_after,j.id
		LIMIT 1 FOR UPDATE OF j,slot SKIP LOCKED`, mode).Scan(&j.ID, &j.CheckpointID, &j.TopicID, &j.Scope.Source, &j.Scope.Kind,
		&j.Scope.Selector, &j.Scope.Mode, &j.Scope.From, &j.Scope.To, &j.Scope.TopicSince, &j.Scope.Basis, &j.Cursor, &j.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.ClaimID = s.IDs.Generate().Int64()
	if j.Scope.Source == "crossref" && j.Scope.Kind == "query" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO query_requests VALUES($1,$2,(now() AT TIME ZONE 'UTC')::date,1)
			ON CONFLICT(topic_id,mode,day) DO UPDATE SET calls=query_requests.calls+1`, j.TopicID, j.Scope.Mode); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE jobs SET status='running',claim_id=$2,lease_until=now()+interval '2 minutes',
		attempts=$3,awaiting_publication=false WHERE id=$1`, j.ID, j.ClaimID, j.Attempts); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE source_slots SET available_at=now()+interval '2 minutes',claim_id=$2,last_mode=$3 WHERE source=$1`,
		j.Scope.Source, j.ClaimID, j.Scope.Mode); err != nil {
		return nil, err
	}
	return &j, tx.Commit()
}

func (s *Store) Change(ctx context.Context, topic string, id int64, action string, restart bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var checkpoint int64
	const scope = ` AND checkpoint_id IN (SELECT c.id FROM crawl_checkpoints c JOIN topics t ON t.id=c.topic_id WHERE t.slug=$2) RETURNING checkpoint_id`
	switch action {
	case "pause":
		err = tx.QueryRowContext(ctx, `UPDATE jobs SET status='paused',claim_id=NULL,lease_until=NULL,awaiting_publication=false
			WHERE id=$1 AND status IN ('queued','running')`+scope, id, topic).Scan(&checkpoint)
	case "resume":
		err = tx.QueryRowContext(ctx, `UPDATE jobs SET status='queued',attempts=0,last_error='',awaiting_publication=false,run_after=clock_timestamp()
			WHERE id=$1 AND (status IN ('paused','failed') OR (status='queued' AND last_error<>''))`+scope, id, topic).Scan(&checkpoint)
	default:
		return ErrJobState
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrJobState
	}
	if err != nil {
		return err
	}
	if action == "resume" && restart {
		_, err = tx.ExecContext(ctx, `UPDATE crawl_checkpoints SET cursor_value='',pages=0,records=0,last_page_digest=NULL WHERE id=$1`, checkpoint)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func lockClaim(ctx context.Context, tx *sql.Tx, j *Job) error {
	var ok bool
	err := tx.QueryRowContext(ctx, "SELECT true FROM jobs WHERE id=$1 AND claim_id=$2 AND status='running' FOR UPDATE", j.ID, j.ClaimID).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLostClaim
	}
	return err
}

func releaseSlot(ctx context.Context, tx *sql.Tx, j *Job, delay time.Duration) error {
	_, err := tx.ExecContext(ctx, `UPDATE source_slots SET claim_id=NULL,
		available_at=clock_timestamp()+greatest(spacing_ms::bigint,$3::bigint)*interval '1 millisecond'
		WHERE source=$1 AND claim_id=$2`, j.Scope.Source, j.ClaimID, delay.Milliseconds())
	return err
}

// Fail stores only caller-supplied safe diagnostics. The committed cursor stays in place.
func (s *Store) Fail(ctx context.Context, j *Job, failure collect.SourceError, sourceDelay time.Duration) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	claimErr := lockClaim(ctx, tx, j)
	if claimErr != nil && !errors.Is(claimErr, ErrLostClaim) {
		return claimErr
	}
	if claimErr == nil {
		state := "failed"
		if failure.Retry || failure.Pending {
			state = "queued"
		}
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET status=$2,claim_id=NULL,lease_until=NULL,last_error=$3,
			run_after=clock_timestamp()+$4::bigint*interval '1 millisecond',awaiting_publication=$5 WHERE id=$1`,
			j.ID, state, failure.Message, failure.After.Milliseconds(), failure.Pending)
		if err != nil {
			return err
		}
	}
	if err = releaseSlot(ctx, tx, j, sourceDelay); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Complete(ctx context.Context, j *Job, p collect.Page) error {
	const chunkSize = 48
	records := p.Records
	for len(records) > chunkSize {
		if err := s.storeChunk(ctx, j, records[:chunkSize], nil); err != nil {
			return err
		}
		records = records[chunkSize:]
	}
	return s.storeChunk(ctx, j, records, &p)
}
func (s *Store) storeChunk(ctx context.Context, j *Job, records []collect.Record, page *collect.Page) error {
	err := s.commitChunk(ctx, j, records, page, false)
	if !recordDataError(err) {
		return err
	}
	// Retry with row savepoints only if PostgreSQL rejected the data representation.
	// Raw JSON from an adapter must itself be valid; keep programming errors visible.
	for _, r := range records {
		if !json.Valid(r.Raw) {
			return err
		}
	}
	return s.commitChunk(ctx, j, records, page, true)
}
func recordDataError(err error) bool {
	var e *pq.Error
	return errors.As(err, &e) && e.Code.Class() == "22"
}
func (s *Store) commitChunk(ctx context.Context, j *Job, records []collect.Record, page *collect.Page, isolate bool) error {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockClaim(ctx, tx, j); err != nil {
		return err
	}
	if len(records) > 0 {
		var keys []string
		for _, r := range records {
			for _, id := range r.IDs {
				keys = append(keys, id.Type+":"+id.Value)
			}
		}
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(k) FROM
   (SELECT DISTINCT hashtextextended(v,71902844002) k FROM unnest($1::text[]) x(v) ORDER BY k) locks`, pq.Array(keys)); err != nil {
			return err
		}
		for _, r := range records {
			if isolate {
				if _, err = tx.ExecContext(ctx, "SAVEPOINT observation"); err != nil {
					return err
				}
			}
			if err = s.ingest(ctx, tx, j, r); err != nil {
				if !isolate || !recordDataError(err) {
					return err
				}
				if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT observation"); err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, `INSERT INTO crawl_rejections(checkpoint_id,cursor_value,reason,raw)
					VALUES($1,$2,'来源字段包含数据库无法表示的值',$3) ON CONFLICT DO NOTHING`, j.CheckpointID, j.Cursor, []byte(r.Raw)); err != nil {
					return err
				}
			}
			if isolate {
				if _, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT observation"); err != nil {
					return err
				}
			}
		}
	}
	if page == nil {
		if _, err = tx.ExecContext(ctx, "UPDATE jobs SET lease_until=clock_timestamp()+interval '2 minutes' WHERE id=$1", j.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE source_slots SET available_at=clock_timestamp()+interval '2 minutes' WHERE claim_id=$1", j.ClaimID); err != nil {
			return err
		}
		return tx.Commit()
	}
	p := *page
	for _, bad := range p.Rejected {
		if _, err = tx.ExecContext(ctx, `INSERT INTO crawl_rejections(checkpoint_id,cursor_value,reason,raw) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, j.CheckpointID, j.Cursor, bad.Reason, []byte(bad.Raw)); err != nil {
			return err
		}
	}
	var digest []byte
	if p.Next != "" {
		if len(p.Records)+len(p.Rejected)+p.Scanned == 0 || (p.Next == j.Cursor && j.Scope.Source != "crossref") {
			return ErrPagination
		}
		h := sha256.New()
		for _, r := range p.Records {
			h.Write([]byte(r.Key))
			h.Write([]byte{0})
		}
		for _, bad := range p.Rejected {
			h.Write(bad.Raw)
		}
		if len(p.Records)+len(p.Rejected) == 0 {
			h.Write([]byte(p.Next))
		}
		digest = h.Sum(nil)
		var repeated bool
		if err = tx.QueryRowContext(ctx, "SELECT last_page_digest IS NOT DISTINCT FROM $2 FROM crawl_checkpoints WHERE id=$1", j.CheckpointID, digest).Scan(&repeated); err != nil {
			return err
		}
		if repeated {
			return ErrPagination
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE crawl_checkpoints SET cursor_value=$2,pages=pages+1,
		records=records+$3,last_page_digest=$4 WHERE id=$1`, j.CheckpointID, p.Next, len(p.Records)+len(p.Rejected), digest)
	if err != nil {
		return err
	}
	state := "done"
	reason := ""
	if p.Next != "" {
		state = "queued"
	}
	_, err = tx.ExecContext(ctx, `UPDATE jobs SET status=$2,claim_id=NULL,lease_until=NULL,attempts=0,
		last_error=$3,run_after=clock_timestamp() WHERE id=$1`, j.ID, state, reason)
	if err != nil {
		return err
	}
	if err = releaseSlot(ctx, tx, j, 0); err != nil {
		return err
	}
	return tx.Commit()
}
