package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/teamsillybees/glean/internal/collect"
)

type PlanOptions struct{ Topic, Source, Selector, Mode, From, To string }

var (
	ErrPlan   = errors.New("请检查模式和起止日期，日期格式为 YYYY-MM-DD")
	ErrScopes = errors.New("找不到匹配的已启用采集配置")
)

// Plan takes a copy of each selector and its dates, so later configuration changes cannot
// silently change the meaning of a saved cursor.
func (s *Store) Plan(ctx context.Context, o PlanOptions) (int, error) {
	if o.Mode != "backfill" && o.Mode != "incremental" {
		return 0, ErrPlan
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var topicID int64
	var since time.Time
	if err = tx.QueryRowContext(ctx, "SELECT id,backfill_from FROM topics WHERE slug=$1", o.Topic).Scan(&topicID, &since); err != nil {
		return 0, err
	}
	if o.To == "" {
		o.To = time.Now().UTC().Format(time.DateOnly)
	}
	to, err := time.Parse(time.DateOnly, o.To)
	if err != nil {
		return 0, ErrPlan
	}
	explicitFrom := o.From != ""
	if o.From == "" {
		o.From = since.Format(time.DateOnly)
		if o.Mode == "incremental" {
			o.From = max(o.From, to.AddDate(0, 0, -6).Format(time.DateOnly))
		}
	}
	from, err := time.Parse(time.DateOnly, o.From)
	if err != nil || from.After(to) {
		return 0, ErrPlan
	}
	rows, err := tx.QueryContext(ctx, `SELECT source,path_kind,selector,edition_year,venue_id,update_clock FROM topic_sources
		WHERE topic_id=$1 AND enabled AND ($2='' OR source=$2) AND ($3='' OR selector=$3)
		ORDER BY source,path_kind,selector`, topicID, o.Source, o.Selector)
	if err != nil {
		return 0, err
	}
	type entry struct {
		source, kind, selector, basis string
		year, venueID                 sql.NullInt64
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.source, &e.kind, &e.selector, &e.year, &e.venueID, &e.basis); err != nil {
			rows.Close()
			return 0, err
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, ErrScopes
	}
	created := 0
	for _, e := range entries {
		if e.kind == "oai" {
			if o.Mode != "incremental" {
				continue
			}
			var tracked bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM paper_identifiers i JOIN topic_memberships m USING(paper_id) WHERE m.topic_id=$1 AND i.id_type='arxiv')`, topicID).Scan(&tracked); err != nil {
				return 0, err
			}
			if !tracked {
				continue
			}
		}
		scope := collect.Scope{Source: e.source, Kind: e.kind, Selector: e.selector, Mode: o.Mode, TopicSince: since.Format(time.DateOnly)}
		start, end := from, to
		scope.Basis = "published"
		epoch := ""
		if o.Mode == "incremental" {
			scope.Basis = e.basis
		}
		if e.year.Valid {
			y := int(e.year.Int64)
			// Completed editions have a stable key. Revisit older volumes monthly, including across New Year.
			if y > to.Year() || (o.Mode == "backfill" && y < from.Year()) || (o.Mode == "incremental" && y < since.Year()) {
				continue
			}
			start = time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
			end = start.AddDate(1, 0, -1)
			scope.Basis = "edition"
			if o.Mode == "incremental" {
				epoch = to.Format("2006-01") + "-01"
			}
		} else if o.Mode == "incremental" && e.basis == "published" && !explicitFrom {
			// Keep the recent window timely. Revisit one completed publication month per day
			// on public indexes that have no accessible update feed.
			months := (to.Year()-since.Year())*12 + int(to.Month()-since.Month())
			if months > 0 {
				index := int(to.Unix()/86400) % months
				first := time.Date(since.Year(), since.Month()+time.Month(index), 1, 0, 0, 0, 0, time.UTC)
				archive := scope
				archive.From = max(scope.TopicSince, first.Format(time.DateOnly))
				archive.To = first.AddDate(0, 1, -1).Format(time.DateOnly)
				added, err := s.enqueue(ctx, tx, topicID, e.venueID, archive, to.Format(time.DateOnly))
				if err != nil {
					return 0, err
				}
				if added {
					created++
				}
			}
		}
		if e.kind == "doi" {
			rows, err := tx.QueryContext(ctx, `SELECT i.id_value FROM paper_identifiers i JOIN topic_memberships m USING(paper_id) WHERE m.topic_id=$1 AND i.id_type='doi' ORDER BY i.id_value`, topicID)
			if err != nil {
				return 0, err
			}
			var dois []string
			for rows.Next() {
				var v string
				if err = rows.Scan(&v); err != nil {
					rows.Close()
					return 0, err
				}
				dois = append(dois, v)
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				return 0, err
			}
			scope.From, scope.To = scope.TopicSince, scope.TopicSince
			for _, v := range dois {
				scope.Selector = v
				ok, err := s.enqueue(ctx, tx, topicID, e.venueID, scope, to.Format("2006-01")+"-01")
				if err != nil {
					return 0, err
				}
				if ok {
					created++
				}
			}
			continue
		}
		for !start.After(end) {
			last := end
			if !e.year.Valid && (o.Mode == "backfill" || scope.Basis == "published") {
				monthEnd := time.Date(start.Year(), start.Month()+1, 0, 0, 0, 0, 0, time.UTC)
				if monthEnd.Before(last) {
					last = monthEnd
				}
			}
			scope.From, scope.To = start.Format(time.DateOnly), last.Format(time.DateOnly)
			added, err := s.enqueue(ctx, tx, topicID, e.venueID, scope, epoch)
			if err != nil {
				return 0, err
			}
			if added {
				created++
			}
			start = last.AddDate(0, 0, 1)
		}
	}
	return created, tx.Commit()
}

func (s *Store) enqueue(ctx context.Context, tx *sql.Tx, topicID int64, venueID sql.NullInt64, scope collect.Scope, epoch string) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO crawl_checkpoints (id,topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since,venue_id,basis,refresh_epoch)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12,'')::date)
 ON CONFLICT(topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since) DO NOTHING RETURNING id`,
		s.IDs.Generate().Int64(), topicID, scope.Source, scope.Kind, scope.Selector, scope.Mode, scope.From, scope.To, scope.TopicSince, venueID, scope.Basis, epoch).Scan(&id)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO jobs(id,checkpoint_id) VALUES($1,$2)", s.IDs.Generate().Int64(), id)
		return err == nil, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if epoch == "" {
		return false, nil
	}
	// A plan never rewinds a paused or running page, or an upstream-imposed cooldown.
	err = tx.QueryRowContext(ctx, `SELECT c.id FROM crawl_checkpoints c JOIN jobs j ON j.checkpoint_id=c.id WHERE
 (c.topic_id,c.source,c.path_kind,c.selector,c.mode,c.window_from,c.window_to,c.topic_since)=($1,$2,$3,$4,$5,$6,$7,$8)
 AND j.status='done' AND (c.refresh_epoch IS NULL OR c.refresh_epoch<$9::date) FOR UPDATE OF j,c`,
		topicID, scope.Source, scope.Kind, scope.Selector, scope.Mode, scope.From, scope.To, scope.TopicSince, epoch).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE crawl_checkpoints SET refresh_epoch=$2,basis=$3,cursor_value='',pages=0,records=0,last_page_digest=NULL WHERE id=$1`, id, epoch, scope.Basis); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE jobs SET status='queued',run_after=now(),attempts=0,last_error='' WHERE checkpoint_id=$1", id)
	return err == nil, err
}
