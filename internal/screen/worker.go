package screen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/catalog"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
)

type Work struct {
	TopicID, PaperID, Lease                 int64
	Stage, Mode, TopicName, TopicSlug, Rule string
	Conflict, Target                        bool
	ConflictFields                          []string
	Threshold                               float64
	Schema                                  catalog.Schema
	Fields                                  collect.Bibliography
	Venue                                   json.RawMessage
	Links                                   []string
	OpenLinks                               []string
	IDs                                     map[string]string
	Previous                                catalog.Verdict
}
type Worker struct {
	Store  *store.Store
	Config Config
}

func (w Worker) claim(ctx context.Context, mode string) (*Work, error) {
	var a Work
	a.Lease = w.Store.IDs.Generate().Int64()
	var schema, fields, ids, previous []byte
	err := w.Store.DB.QueryRowContext(ctx, `WITH pick AS (
      SELECT j.topic_id,j.paper_id FROM screening_jobs j JOIN topic_memberships m USING(topic_id,paper_id)
      WHERE NOT m.manual AND ($1='' OR m.discovery_mode=$1) AND j.status IN ('queued','waiting','running') AND j.available_at<=now()
      ORDER BY j.available_at,j.paper_id FOR UPDATE OF j SKIP LOCKED LIMIT 1
    ), claimed AS (UPDATE screening_jobs j SET status='running',claim=$2,available_at=now()+interval '6 minutes'
      FROM pick WHERE (j.topic_id,j.paper_id)=(pick.topic_id,pick.paper_id) RETURNING j.*)
    SELECT t.id,p.id,c.stage,m.discovery_mode,t.name,t.slug,t.screening_rule,p.has_field_conflict,t.jev_threshold,t.facet_schema,p.fields,
      ARRAY(SELECT DISTINCT link FROM source_observations WHERE paper_id=p.id AND link<>''),
      copies.open_urls,
      jsonb_strip_nulls(jsonb_build_object('name',p.canonical_venue,'ccf',v.ccf,'jif',v.jif,'year',v.metric_year,'source',v.metric_source)),
      coalesce((SELECT jsonb_object_agg(id_type,id_value) FROM paper_identifiers WHERE paper_id=p.id),'{}'),
      EXISTS(SELECT FROM crawl_hits h JOIN crawl_checkpoints k ON k.id=h.checkpoint_id JOIN source_observations o ON h.observation_id=o.id
          WHERE k.topic_id=t.id AND o.paper_id=p.id AND k.path_kind IN ('volume','issn')),m.machine,p.conflict_fields
    FROM claimed c JOIN topics t ON t.id=c.topic_id JOIN papers p ON p.id=c.paper_id JOIN topic_memberships m USING(topic_id,paper_id)
    LEFT JOIN venues v ON v.name=p.canonical_venue
    CROSS JOIN LATERAL (WITH latest AS (
        SELECT DISTINCT ON(source,source_key) fields FROM source_observations WHERE paper_id=p.id
        ORDER BY source,source_key,CASE WHEN version ~ '^v[0-9]{1,8}$' THEN substring(version,2)::int END DESC NULLS LAST,fetched_at DESC,id DESC)
        SELECT ARRAY(SELECT DISTINCT fields->>'open_url' FROM latest WHERE fields->>'open_url'<>'' AND glean_public_license(fields->>'license')) open_urls) copies`, mode, a.Lease).
		Scan(&a.TopicID, &a.PaperID, &a.Stage, &a.Mode, &a.TopicName, &a.TopicSlug, &a.Rule, &a.Conflict, &a.Threshold, &schema, &fields, pq.Array(&a.Links), pq.Array(&a.OpenLinks), &a.Venue, &ids, &a.Target, &previous, pq.Array(&a.ConflictFields))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range []struct {
		raw    []byte
		target any
	}{{schema, &a.Schema}, {fields, &a.Fields}, {ids, &a.IDs}, {previous, &a.Previous}} {
		if err = json.Unmarshal(entry.raw, entry.target); err != nil {
			return nil, err
		}
	}
	return &a, nil
}
func (w Worker) reserve(ctx context.Context, name, mode string, p Provider, tokens int) error {
	share := w.Config.BackfillPercent
	if p.URL == "" || p.Key == "" || p.Model == "" || p.RPM <= 0 || p.Calls <= 0 || p.Tokens <= 0 || share < 0 || share > 100 {
		return errConfig
	}
	calls, limit := p.Calls*share/100, p.Tokens*share/100
	if mode == "incremental" {
		calls, limit = p.Calls-calls, p.Tokens-limit
	}
	tx, err := w.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ok bool
	err = tx.QueryRowContext(ctx, `INSERT INTO model_rate VALUES($1,clock_timestamp()+interval '1 minute'/$2::float8)
       ON CONFLICT(provider) DO UPDATE SET next_call=excluded.next_call WHERE model_rate.next_call<=clock_timestamp() RETURNING true`, name, p.RPM).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return errRate
	}
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO model_usage(provider,mode,day,calls,reserved)
      SELECT $1,$2,(now() AT TIME ZONE 'UTC')::date,1,$3::bigint WHERE $4::int>=1 AND $3<=$5::bigint
      ON CONFLICT(provider,mode,day) DO UPDATE SET calls=model_usage.calls+1,reserved=model_usage.reserved+excluded.reserved
      WHERE model_usage.calls<$4 AND model_usage.reserved+excluded.reserved<=$5 RETURNING true`, name, mode, tokens, calls, limit).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return errBudget
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func outsideDiscipline(categories []string) bool {
	if len(categories) == 0 {
		return false
	}
	for _, c := range categories {
		if !strings.HasPrefix(c, "astro-ph") && !slices.Contains([]string{"gr-qc", "hep-ph", "hep-th", "nucl-th", "nucl-ex"}, c) {
			return false
		}
	}
	return true
}
func (w Worker) save(ctx context.Context, a *Work, next, model string, evaluation any, v *catalog.Verdict) error {
	tx, err := w.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	status := "queued"
	if next == "done" {
		status = "done"
	}
	res, err := tx.ExecContext(ctx, `UPDATE screening_jobs SET stage=$4,status=$5,available_at=now(),claim=NULL,last_error=''
      WHERE topic_id=$1 AND paper_id=$2 AND claim=$3`, a.TopicID, a.PaperID, a.Lease, next, status)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	raw, err := json.Marshal(evaluation)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO screening_evaluations(id,topic_id,paper_id,stage,model,schema_version,result) VALUES($1,$2,$3,$4,$5,$6,$7)`, w.Store.IDs.Generate().Int64(), a.TopicID, a.PaperID, a.Stage, model, a.Schema.Version, string(raw))
	if err != nil {
		return err
	}
	if v != nil {
		tags, err := a.Schema.Tags(*v)
		if err != nil {
			return err
		}
		record, err := json.Marshal(v)
		if err != nil {
			return err
		}
		public := *v
		if v.Card != nil {
			public.Status = "待核实"
			public.Card = nil
		}
		projection, err := json.Marshal(public)
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `UPDATE topic_memberships SET inclusion_status=$3,facet_tags=$4,review=$5,machine=$6
            WHERE topic_id=$1 AND paper_id=$2 AND NOT manual`, a.TopicID, a.PaperID, public.Status, pq.Array(tags), string(projection), string(record))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 && next == "done" {
			if v.Card != nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO adjudication_cards VALUES($1,$2,$3,false) ON CONFLICT(topic_id,paper_id) DO UPDATE SET recommendation=excluded.recommendation,resolved=false`, a.TopicID, a.PaperID, string(record))
			} else {
				_, err = tx.ExecContext(ctx, "UPDATE adjudication_cards SET resolved=true WHERE topic_id=$1 AND paper_id=$2", a.TopicID, a.PaperID)
			}
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
func (w Worker) process(ctx context.Context, a *Work) error {
	depth := "仅题录"
	if a.Fields.Abstract != "" {
		depth = "已读摘要"
	}
	if a.Stage == "L1" {
		reason := "学科未排除，进入初筛"
		if a.Target {
			reason = "已配置载体整卷或 ISSN，进入初筛"
		} else if a.TopicSlug == store.DefaultTopic && outsideDiscipline(a.Fields.Categories) {
			v := a.Schema.Pending("明确非主题")
			v.Depth = "仅题录"
			return w.save(ctx, a, "done", "学科分流", map[string]any{"categories": a.Fields.Categories, "reason": "全部学科属于主题以外的物理学分支"}, &v)
		}
		return w.save(ctx, a, "L2", "学科分流", map[string]any{"reason": reason, "categories": a.Fields.Categories}, nil)
	}
	var full string
	var err error
	if a.Stage == "L3_TEXT" {
		full, err = w.Config.Text(ctx, *a)
		if err != nil && !errors.Is(err, ErrNoText) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var attempts int
			if dbErr := w.Store.DB.QueryRowContext(ctx, `UPDATE screening_jobs SET text_failures=text_failures+1
				WHERE topic_id=$1 AND paper_id=$2 AND claim=$3 RETURNING text_failures`, a.TopicID, a.PaperID, a.Lease).Scan(&attempts); dbErr != nil {
				return dbErr
			}
			if attempts < 3 {
				return err
			}
			full = ""
		}
		if full == "" {
			v := a.Previous
			if !v.Card.Valid() {
				return errModel
			}
			v.Card.Reason = "缺正文方法段 · " + v.Card.Reason
			v.NeedsText = false
			return w.save(ctx, a, "done", "公开正文", map[string]string{"result": "无可提取的开放正文"}, &v)
		}
		depth = "已核正文"
	}
	provider, name := w.Config.Terra, "terra"
	if a.Stage == "L2" {
		provider, name = w.Config.Jev, "jev"
	}
	b, err := payload(*a, provider, full)
	if err != nil {
		return err
	}
	if err = w.reserve(ctx, name, a.Mode, provider, len(b)+4608); err != nil {
		return err
	}
	reply, err := post(ctx, w.Config.Client, provider, b)
	if err != nil {
		return err
	}
	if a.Stage == "L2" {
		var j JevResult
		if json.Unmarshal(reply, &j) != nil {
			return errModel
		}
		outside, err := j.outside(a.Threshold)
		if err != nil {
			return err
		}
		if outside {
			v := a.Schema.Pending("明确非主题")
			v.Depth = depth
			return w.save(ctx, a, "done", j.Model, j, &v)
		}
		return w.save(ctx, a, "L3", j.Model, j, nil)
	}
	v, model, err := decodeVerdict(reply, *a, full)
	if err != nil {
		return err
	}
	v.Depth = depth
	next := "done"
	if v.NeedsText && a.Stage == "L3" {
		next = "L3_TEXT"
	} else if a.Stage == "L3_TEXT" {
		v.NeedsText = false
	}
	return w.save(ctx, a, next, model, v, &v)
}
func (w Worker) Step(ctx context.Context, mode string) (bool, error) {
	a, err := w.claim(ctx, mode)
	if a == nil || err != nil {
		return false, err
	}
	err = w.process(ctx, a)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	delay := 5 * time.Minute
	reason := "判读未完成，将重试"
	switch {
	case errors.Is(err, errRate):
		delay = time.Second
		reason = errRate.Error()
	case errors.Is(err, errConfig), errors.Is(err, errBudget), errors.Is(err, errModel), errors.Is(err, catalog.ErrClassification):
		reason = err.Error()
	case strings.HasPrefix(err.Error(), "模型"):
		reason = err.Error()
	}
	_, err = w.Store.DB.ExecContext(ctx, `UPDATE screening_jobs SET status='waiting',available_at=now()+$4::bigint*interval '1 millisecond',last_error=$5,claim=NULL
      WHERE topic_id=$1 AND paper_id=$2 AND claim=$3`, a.TopicID, a.PaperID, a.Lease, delay.Milliseconds(), reason)
	return true, err
}
func (w Worker) Run(ctx context.Context, mode string) error {
	for ctx.Err() == nil {
		worked, err := w.Step(ctx, mode)
		if err != nil && !store.Transient(err) {
			return err
		}
		if !worked || err != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	return ctx.Err()
}
