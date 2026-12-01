package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/collect"
)

func (s *Store) ingest(ctx context.Context, tx *sql.Tx, j *Job, r collect.Record) (int64, error) {
	kinds, values := make([]string, len(r.IDs)), make([]string, len(r.IDs))
	for i, id := range r.IDs {
		kinds[i], values[i] = id.Type, id.Value
	}
	var owners pq.Int64Array
	var conflict bool
	err := tx.QueryRowContext(ctx, `WITH incoming(kind,val) AS (SELECT * FROM unnest($1::text[],$2::text[])),
		owners AS (SELECT DISTINCT i.paper_id FROM paper_identifiers i JOIN incoming n
			ON (i.id_type,i.id_value)=(n.kind,n.val)),
		all_ids AS (SELECT * FROM incoming UNION SELECT id_type,id_value FROM paper_identifiers JOIN owners USING (paper_id))
		SELECT ARRAY(SELECT paper_id FROM owners ORDER BY paper_id),
			EXISTS (SELECT FROM all_ids WHERE kind NOT IN ('history','epmc') GROUP BY kind HAVING count(*)>1)`, pq.Array(kinds), pq.Array(values)).Scan(&owners, &conflict)
	if err != nil {
		return 0, err
	}
	var paper sql.NullInt64
	issue := ""
	if conflict {
		issue = "同类显式标识指向不同条目"
	} else if len(owners) > 1 {
		var different bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM topic_memberships WHERE paper_id=ANY($1) AND manual
			GROUP BY topic_id HAVING count(DISTINCT inclusion_status) FILTER (WHERE inclusion_status<>'待核实')>1
			OR count(DISTINCT facet_tags) FILTER (WHERE cardinality(facet_tags)>0)>1)`, owners).Scan(&different)
		if err != nil {
			return 0, err
		}
		if different {
			issue = "现有主题分类不同，归并前需核对"
		}
	}
	if issue == "" {
		paper.Valid = true
		if len(owners) == 0 {
			paper.Int64 = s.IDs.Generate().Int64()
			if _, err = tx.ExecContext(ctx, "INSERT INTO papers (id) VALUES ($1)", paper.Int64); err != nil {
				return 0, err
			}
		} else {
			paper.Int64 = owners[0]
			for _, other := range owners[1:] {
				if err = joinPapers(ctx, tx, paper.Int64, other); err != nil {
					return 0, err
				}
			}
		}
		_, err = tx.ExecContext(ctx, `WITH added AS (
			INSERT INTO paper_identifiers(id_type,id_value,paper_id,independently_seen)
			SELECT kind,val,$3,$4 FROM unnest($1::text[],$2::text[]) n(kind,val)
			ON CONFLICT(id_type,id_value) DO UPDATE SET independently_seen=true
			  WHERE excluded.independently_seen AND NOT paper_identifiers.independently_seen RETURNING id_type,id_value
		), linked AS (
			SELECT DISTINCT r.paper_id FROM paper_relations r JOIN added a
			ON (a.id_type,a.id_value)=(r.target_type,r.target_value) WHERE r.paper_id<>$3
		) UPDATE papers SET changed_at=clock_timestamp()
			WHERE id IN (SELECT paper_id FROM linked UNION SELECT $3 WHERE EXISTS(SELECT FROM linked))`,
			pq.Array(kinds), pq.Array(values), paper.Int64, j.Scope.Source != "history")
		if err != nil {
			return 0, err
		}
	}
	rank := 2
	switch j.Scope.Source {
	case "crossref", "acl", "openreview", "arxiv", "pubmed", "biorxiv", "medrxiv":
		rank = 1
	case "history":
		rank = 9
	}
	fields, err := json.Marshal(r.Bibliography)
	if err != nil {
		return 0, err
	}
	observedIDs := map[string]string{}
	for _, id := range r.IDs {
		observedIDs[id.Type] = id.Value
	}
	observed, _ := json.Marshal(observedIDs)
	var observation int64
	err = tx.QueryRowContext(ctx, `INSERT INTO source_observations
		(id,paper_id,source,source_key,link,fields,version,source_rank,raw,raw_digest,identity_issue,observed_ids)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,sha256(convert_to($9::jsonb::text,'UTF8')),$10,$11)
		ON CONFLICT (source,source_key,raw_digest) DO UPDATE SET fetched_at=clock_timestamp(),
		paper_id=excluded.paper_id,identity_issue=excluded.identity_issue,
		fields=excluded.fields,source_rank=excluded.source_rank,observed_ids=excluded.observed_ids RETURNING id`, s.IDs.Generate().Int64(),
		paper, j.Scope.Source, r.Key, r.URL, string(fields), r.Version, rank, string(r.Raw), issue, string(observed)).Scan(&observation)
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO crawl_hits VALUES ($1,$2) ON CONFLICT DO NOTHING`, j.CheckpointID, observation); err != nil {
		return 0, err
	}
	if !paper.Valid {
		return observation, nil
	}
	if r.Version != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE papers SET changed_at=clock_timestamp() WHERE id=$1 AND
  EXISTS(SELECT FROM source_observations WHERE paper_id=$1 AND version<>'' AND version<>$2)
  AND NOT EXISTS(SELECT FROM paper_versions WHERE paper_id=$1 AND version=$2)`, paper.Int64, r.Version); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO paper_versions VALUES($1,$2) ON CONFLICT DO NOTHING`, paper.Int64, r.Version); err != nil {
			return 0, err
		}
	}
	for _, rel := range r.Relations {
		res, relErr := tx.ExecContext(ctx, `INSERT INTO paper_relations VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			paper.Int64, rel.Kind, rel.Target.Type, rel.Target.Value)
		if relErr != nil {
			return 0, relErr
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if _, err = tx.ExecContext(ctx, `WITH target AS (SELECT paper_id FROM paper_identifiers
				WHERE id_type=$2 AND id_value=$3 AND paper_id<>$1)
				UPDATE papers SET changed_at=clock_timestamp() WHERE EXISTS(SELECT FROM target)
				AND (id=$1 OR id IN (SELECT paper_id FROM target))`, paper.Int64, rel.Target.Type, rel.Target.Value); err != nil {
				return 0, err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO topic_memberships(topic_id,paper_id,discovery_mode) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING", j.TopicID, paper.Int64, j.Scope.Mode); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, "SELECT glean_ingest_refresh($1)", paper.Int64)
	return observation, err
}

// A later observation may explicitly connect two previously disjoint sets of identifiers.
// Move their provenance and earliest discovery dates before retiring the redundant row.
func joinPapers(ctx context.Context, tx *sql.Tx, keep, other int64) error {
	queries := []string{
		`INSERT INTO paper_anchors(topic_id,paper_id,seen_at) SELECT topic_id,$2,first_seen_at FROM topic_memberships WHERE paper_id=$2 AND $1::bigint<>$2 ON CONFLICT DO NOTHING`,
		`UPDATE papers SET merged_into=$1 WHERE id=$2 OR merged_into=$2`,
		`UPDATE papers SET first_seen_at=least(first_seen_at,(SELECT first_seen_at FROM papers WHERE id=$2)) WHERE id=$1`,
		`INSERT INTO topic_memberships (topic_id,paper_id,first_seen_at,inclusion_status,facet_tags,manual,review,machine,discovery_mode)
		 SELECT topic_id,$1,first_seen_at,inclusion_status,facet_tags,manual,review,machine,discovery_mode FROM topic_memberships WHERE paper_id=$2
		 ON CONFLICT (topic_id,paper_id) DO UPDATE SET first_seen_at=least(topic_memberships.first_seen_at,excluded.first_seen_at),
		 inclusion_status=CASE WHEN excluded.manual OR (NOT topic_memberships.manual AND topic_memberships.inclusion_status='待核实') THEN excluded.inclusion_status ELSE topic_memberships.inclusion_status END,
		 facet_tags=CASE WHEN excluded.manual OR (NOT topic_memberships.manual AND topic_memberships.inclusion_status='待核实') THEN excluded.facet_tags ELSE topic_memberships.facet_tags END,
         manual=topic_memberships.manual OR excluded.manual,machine=CASE WHEN topic_memberships.machine='{}' THEN excluded.machine ELSE topic_memberships.machine END,review=CASE WHEN excluded.manual OR topic_memberships.review='{}' THEN excluded.review ELSE topic_memberships.review END`,
		`INSERT INTO paper_versions SELECT $1,version FROM paper_versions WHERE paper_id=$2 ON CONFLICT DO NOTHING`,
		`INSERT INTO paper_relations SELECT $1,kind,target_type,target_value FROM paper_relations WHERE paper_id=$2 ON CONFLICT DO NOTHING`,
		`UPDATE field_resolutions SET paper_id=$1 WHERE paper_id=$2`,
		`UPDATE human_decisions SET paper_id=$1 WHERE paper_id=$2`,
		`UPDATE screening_evaluations SET paper_id=$1 WHERE paper_id=$2`,
		`INSERT INTO adjudication_cards SELECT topic_id,$1,recommendation,resolved FROM adjudication_cards WHERE paper_id=$2 ON CONFLICT DO NOTHING`,
		`UPDATE adjudication_cards a SET resolved=true FROM topic_memberships m WHERE (a.topic_id,a.paper_id)=(m.topic_id,m.paper_id) AND m.paper_id=$1 AND m.manual AND $1<>$2`,
		`UPDATE screening_jobs j SET status='done',claim=NULL FROM topic_memberships m WHERE
			(j.topic_id,j.paper_id)=(m.topic_id,m.paper_id) AND m.paper_id=$1 AND m.manual AND $1<>$2`,
		`INSERT INTO user_paper_states SELECT user_id,$1,reading,tags,updated_at FROM user_paper_states WHERE paper_id=$2
           ON CONFLICT(user_id,paper_id) DO UPDATE SET reading=excluded.reading,tags=excluded.tags,updated_at=excluded.updated_at WHERE user_paper_states.updated_at<excluded.updated_at`,
		`UPDATE paper_identifiers SET paper_id=$1 WHERE paper_id=$2`,
		`UPDATE source_observations SET paper_id=$1 WHERE paper_id=$2`,
	}
	for _, q := range queries {
		if _, err := tx.ExecContext(ctx, q, keep, other); err != nil {
			return err
		}
	}
	for _, q := range []string{"DELETE FROM adjudication_cards WHERE paper_id=$1", "DELETE FROM screening_jobs WHERE paper_id=$1", "DELETE FROM user_paper_states WHERE paper_id=$1", "DELETE FROM topic_memberships WHERE paper_id=$1", "DELETE FROM paper_relations WHERE paper_id=$1"} {
		if _, err := tx.ExecContext(ctx, q, other); err != nil {
			return err
		}
	}
	return nil
}
