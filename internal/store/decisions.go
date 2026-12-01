package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/catalog"
	"slices"
	"strings"
	"time"
)

type Decision struct {
	Verdict catalog.Verdict `json:"verdict"`
	Reason  string          `json:"reason"`
	Adopt   bool            `json:"adopt"`
}

func (s *Store) Decide(ctx context.Context, slug string, id, user int64, d Decision) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Take the same lock order as a finishing model call.
	if _, err = tx.ExecContext(ctx, "SELECT 1 FROM screening_jobs WHERE paper_id=$1 AND topic_id=(SELECT id FROM topics WHERE slug=$2) FOR UPDATE", id, slug); err != nil {
		return err
	}
	var schema catalog.Schema
	var raw []byte
	var topic int64
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.facet_schema FROM topic_memberships m JOIN topics t ON t.id=m.topic_id
       WHERE m.paper_id=$1 AND t.slug=$2 FOR UPDATE OF m`, id, slug).Scan(&topic, &raw)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &schema); err != nil {
		return err
	}
	if d.Adopt {
		err = tx.QueryRowContext(ctx, "SELECT recommendation FROM adjudication_cards WHERE topic_id=$1 AND paper_id=$2 AND NOT resolved FOR UPDATE", topic, id).Scan(&raw)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &d.Verdict); err != nil {
			return err
		}
		if d.Reason == "" {
			d.Reason = "采纳判读建议"
		}
	}
	tags, err := schema.Tags(d.Verdict)
	if err != nil || strings.TrimSpace(d.Reason) == "" || len(d.Reason) > 4000 {
		return ErrInput
	}
	d.Verdict.NeedsText = false
	d.Verdict.Card = nil
	if !slices.Contains([]string{"仅题录", "已读摘要", "已核正文"}, d.Verdict.Depth) {
		d.Verdict.Depth = "仅题录"
	}
	raw, err = json.Marshal(d.Verdict)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO human_decisions(id,topic_id,paper_id,user_id,result,reason) VALUES($1,$2,$3,$4,$5,$6)", s.IDs.Generate().Int64(), topic, id, user, string(raw), d.Reason)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE topic_memberships SET review=$3,manual=true,inclusion_status=$4,facet_tags=$5 WHERE topic_id=$1 AND paper_id=$2", topic, id, string(raw), d.Verdict.Status, pq.Array(tags))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE adjudication_cards SET resolved=true WHERE topic_id=$1 AND paper_id=$2", topic, id)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE screening_jobs SET status='done',claim=NULL WHERE topic_id=$1 AND paper_id=$2", topic, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type Correction struct {
	Field  string          `json:"field"`
	Value  json.RawMessage `json:"value"`
	Reason string          `json:"reason"`
}

func (s *Store) Correct(ctx context.Context, id, user int64, c Correction) error {
	if !slices.Contains([]string{"title", "venue", "authors", "published", "track", "print_date", "online_date", "preprint_date"}, c.Field) || len(c.Value) > 32000 || strings.TrimSpace(c.Reason) == "" || len(c.Reason) > 4000 {
		return ErrInput
	}
	if c.Field == "authors" {
		var a []string
		if json.Unmarshal(c.Value, &a) != nil || len(a) == 0 {
			return ErrInput
		}
	} else {
		var str string
		if json.Unmarshal(c.Value, &str) != nil || strings.TrimSpace(str) == "" {
			return ErrInput
		}
		if c.Field == "published" || strings.HasSuffix(c.Field, "_date") {
			if !validDatePrecision(str) {
				return ErrInput
			}
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT id FROM papers WHERE id=$1 AND merged_into IS NULL FOR UPDATE", id).Scan(&id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO field_resolutions(id,paper_id,user_id,field,value,reason) VALUES($1,$2,$3,$4,$5,$6)", s.IDs.Generate().Int64(), id, user, c.Field, string(c.Value), c.Reason)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "SELECT glean_ingest_refresh($1)", id)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Assessment(ctx context.Context, slug string, id int64) (map[string]any, error) {
	var review, card, fixes, routing []byte
	var manual bool
	var stage, status, last string
	err := s.DB.QueryRowContext(ctx, `SELECT m.review,m.manual,coalesce(c.recommendation,'null'),coalesce(j.stage,'L1'),coalesce(j.status,'queued'),coalesce(j.last_error,''),
      coalesce((SELECT jsonb_agg(jsonb_build_object('field',f.field,'value',f.value,'reason',f.reason,'at',f.created_at) ORDER BY f.id DESC) FROM field_resolutions f WHERE f.paper_id=m.paper_id),'[]'),
      coalesce((SELECT jsonb_agg(jsonb_build_object('at',e.created_at,'reason',e.result->>'reason','categories',e.result->'categories') ORDER BY e.id DESC)
        FROM screening_evaluations e WHERE (e.topic_id,e.paper_id)=(m.topic_id,m.paper_id) AND e.stage='L1'),'[]')
      FROM topic_memberships m JOIN topics t ON t.id=m.topic_id LEFT JOIN screening_jobs j USING(topic_id,paper_id)
      LEFT JOIN adjudication_cards c ON (c.topic_id,c.paper_id)=(m.topic_id,m.paper_id) AND NOT resolved
      WHERE t.slug=$2 AND m.paper_id=$1`, id, slug).Scan(&review, &manual, &card, &stage, &status, &last, &fixes, &routing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return map[string]any{"review": json.RawMessage(review), "manual": manual, "card": json.RawMessage(card), "stage": stage, "status": status, "message": last, "corrections": json.RawMessage(fixes), "routing": json.RawMessage(routing)}, err
}

func validDatePrecision(s string) bool {
	for _, layout := range []string{"2006", "2006-01", time.DateOnly} {
		if _, e := time.Parse(layout, s); e == nil {
			return true
		}
	}
	return false
}
