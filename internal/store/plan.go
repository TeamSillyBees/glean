package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
	var windows []plannedWindow
	add := func(v sql.NullInt64, scope collect.Scope, epoch string) {
		windows = append(windows, s.newWindow(v, scope, epoch))
	}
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
				if e.kind == "feed" {
					day := first
					if day.Before(since) {
						day = since
					}
					for ; day.Before(first.AddDate(0, 1, 0)); day = day.AddDate(0, 0, 1) {
						archive.From, archive.To = day.Format(time.DateOnly), day.Format(time.DateOnly)
						add(e.venueID, archive, to.Format(time.DateOnly))
					}
				} else {
					add(e.venueID, archive, to.Format(time.DateOnly))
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
				add(e.venueID, scope, to.Format("2006-01")+"-01")
			}
			continue
		}
		for !start.After(end) {
			last := end
			if e.source == "pubmed" || e.kind == "feed" {
				last = start
			} else if !e.year.Valid && (o.Mode == "backfill" || scope.Basis == "published") {
				monthEnd := time.Date(start.Year(), start.Month()+1, 0, 0, 0, 0, 0, time.UTC)
				if monthEnd.Before(last) {
					last = monthEnd
				}
			}
			scope.From, scope.To = start.Format(time.DateOnly), last.Format(time.DateOnly)
			if o.Mode == "incremental" && (e.source == "pubmed" || e.kind == "feed") {
				epoch = to.Format(time.DateOnly)
			}
			add(e.venueID, scope, epoch)
			start = last.AddDate(0, 0, 1)
		}
	}
	created, err := s.enqueueWindows(ctx, tx, topicID, windows)
	if err != nil {
		return 0, err
	}
	return created, tx.Commit()
}

type plannedWindow struct {
	collect.Scope
	ID, Job, Venue int64
	Epoch          string
}

func (s *Store) newWindow(venue sql.NullInt64, scope collect.Scope, epoch string) plannedWindow {
	return plannedWindow{Scope: scope, ID: s.IDs.Generate().Int64(), Job: s.IDs.Generate().Int64(), Venue: venue.Int64, Epoch: epoch}
}

// Insert all checkpoints and their jobs in the planner's transaction. The second statement
// locks completed jobs before rewinding them for a later refresh.
func (s *Store) enqueueWindows(ctx context.Context, tx *sql.Tx, topic int64, windows []plannedWindow) (int, error) {
	const incoming = `WITH incoming AS (SELECT * FROM jsonb_to_recordset($1::jsonb) AS r(
		"ID" bigint,"Job" bigint,"Venue" bigint,"Source" text,"Kind" text,"Selector" text,"Mode" text,
		"From" date,"To" date,"TopicSince" date,"Basis" text,"Epoch" text)), `
	const insert = incoming + `added AS (INSERT INTO crawl_checkpoints(id,topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since,venue_id,basis,refresh_epoch)
		SELECT "ID",$2,"Source","Kind","Selector","Mode","From","To","TopicSince",nullif("Venue",0),"Basis",nullif("Epoch",'')::date FROM incoming
		ON CONFLICT(topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since) DO NOTHING RETURNING id)
		INSERT INTO jobs(id,checkpoint_id) SELECT i."Job",a.id FROM incoming i JOIN added a ON a.id=i."ID"`
	const refresh = incoming + `due AS (SELECT c.id,i."Epoch"::date epoch,i."Basis" basis FROM incoming i
		JOIN crawl_checkpoints c ON (c.topic_id,c.source,c.path_kind,c.selector,c.mode,c.window_from,c.window_to,c.topic_since)
			=($2,i."Source",i."Kind",i."Selector",i."Mode",i."From",i."To",i."TopicSince")
		JOIN jobs j ON j.checkpoint_id=c.id WHERE j.status='done' AND nullif(i."Epoch",'')::date>coalesce(c.refresh_epoch,'-infinity')
		ORDER BY c.id FOR UPDATE OF j,c),
		reset AS (UPDATE crawl_checkpoints c SET refresh_epoch=d.epoch,basis=d.basis,cursor_value='',pages=0,records=0,last_page_digest=NULL,bypass_shared=false
			FROM due d WHERE c.id=d.id RETURNING c.id),
		discarded AS (DELETE FROM shared_crawl_pages p USING reset WHERE p.checkpoint_id=reset.id)
		UPDATE jobs SET status='queued',run_after=now(),attempts=0,last_error='' FROM reset WHERE checkpoint_id=reset.id`
	created := 0
	for len(windows) > 0 {
		n := min(1000, len(windows))
		batch := windows[:n]
		windows = windows[n:]
		b, err := json.Marshal(batch)
		if err != nil {
			return 0, err
		}
		statements := []string{insert}
		for _, w := range batch {
			if w.Epoch != "" {
				statements = append(statements, refresh)
				break
			}
		}
		for _, q := range statements {
			res, err := tx.ExecContext(ctx, q, string(b), topic)
			if err != nil {
				return 0, err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return 0, err
			}
			created += int(count)
		}
	}
	return created, nil
}
