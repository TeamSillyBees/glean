package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/catalog"
	"slices"
	"strings"
)

type Agreement struct {
	Compared int `json:"compared"`
	Equal    int `json:"equal"`
}
type Totals struct {
	All       int                  `json:"all"`
	Eligible  int                  `json:"eligible"`
	Found     int                  `json:"found"`
	Reasons   map[string]int       `json:"reasons"`
	Agreement map[string]Agreement `json:"agreement"`
}
type ComparedItem struct {
	Key         string              `json:"key"`
	Title       string              `json:"title"`
	Reason      string              `json:"reason"`
	Paper       string              `json:"paper,omitempty"`
	Expected    map[string][]string `json:"expected"`
	Actual      string              `json:"actual,omitempty"`
	Differences []string            `json:"differences,omitempty"`
}
type Report struct {
	Totals   Totals         `json:"totals"`
	Previous *Totals        `json:"previous,omitempty"`
	Items    []ComparedItem `json:"items"`
	Matching int            `json:"matching"`
}
type Comparison struct {
	Search SearchRequest `json:"search"`
	Reason string        `json:"reason"`
	Offset int           `json:"offset"`
	Save   bool          `json:"save"`
}

func acceptable(e map[string][]string) []string {
	if len(e["status"]) > 0 {
		return e["status"]
	}
	// The historical label combined two results. Preserve that granularity in the comparison.
	if slices.Contains(e["topic_status"], "范围外／方法对照") {
		return []string{"明确非主题", "邻近工作或方法对照"}
	}
	if !slices.Contains(e["topic_status"], "已核相关或参考") {
		return nil
	}
	for _, v := range e["publication_eligibility"] {
		switch v {
		case "特殊分轨":
			return []string{"特殊分轨"}
		case "符合":
			return []string{"正式纳入", "邻近工作或方法对照"}
		case "条件外":
			return []string{"发表门槛之外"}
		}
	}
	return nil
}
func (s *Store) Compare(ctx context.Context, setID int64, c Comparison) (Report, error) {
	rep := Report{Items: []ComparedItem{}, Totals: Totals{Reasons: map[string]int{}, Agreement: map[string]Agreement{}}}
	if c.Offset < 0 {
		return rep, ErrInput
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	var since int
	var until int
	if err = tx.QueryRowContext(ctx, `SELECT extract(year from t.backfill_from)::int, extract(year from current_date)::int
       FROM reference_sets s JOIN topics t ON t.id=s.topic_id WHERE s.id=$1`, setID).Scan(&since, &until); err != nil {
		return rep, err
	}
	q, err := matches(c.Search)
	if err != nil {
		return rep, err
	}
	prefix, base, q, err := filterSQL(c.Search, q)
	if err != nil {
		return rep, err
	}
	sqlText := prefix + `, visible AS MATERIALIZED (SELECT w.paper_id ` + base + `),
    refs AS MATERIALIZED (SELECT * FROM reference_items WHERE set_id=` + q.arg(setID) + `),
    hits AS (
      SELECT r.item_key,i.paper_id FROM refs r CROSS JOIN LATERAL jsonb_each_text(r.ids) k JOIN paper_identifiers i ON (i.id_type,i.id_value)=(k.key,k.value) AND i.independently_seen
      UNION SELECT r.item_key,o.paper_id FROM refs r JOIN source_observations o ON o.link=r.link AND r.link<>'' AND o.source<>'history' AND o.paper_id IS NOT NULL
    ), discovered AS (SELECT h.item_key,array_agg(DISTINCT h.paper_id) ids FROM hits h JOIN papers p ON p.id=h.paper_id
        JOIN topic_memberships m ON m.paper_id=p.id AND m.topic_id=1 WHERE cardinality(array_remove(p.sources,'history'))>0 GROUP BY h.item_key)
    SELECT r.item_key,r.title,r.expected,r.year,coalesce(d.ids,'{}'),coalesce(m.machine,'{}'),vs.paper_id IS NOT NULL,
      EXISTS(SELECT FROM papers p WHERE lower(p.title)=lower(r.title) AND r.title<>'' AND p.merged_into IS NULL AND cardinality(array_remove(p.sources,'history'))>0),
      EXISTS(SELECT FROM topic_sources ts JOIN venues v ON v.id=ts.venue_id WHERE ts.topic_id=1 AND ts.enabled AND lower(v.name)=lower(r.venue) AND (ts.edition_year IS NULL OR ts.edition_year=r.year)),
      EXISTS(SELECT FROM crawl_checkpoints cp JOIN jobs j ON j.checkpoint_id=cp.id JOIN venues v ON v.id=cp.venue_id
        WHERE cp.topic_id=1 AND lower(v.name)=lower(r.venue) AND r.year BETWEEN extract(year FROM cp.window_from) AND extract(year FROM cp.window_to)
        AND (cp.path_kind<>'volume' OR r.ids->>'acl' LIKE cp.selector||'.%' OR r.link LIKE '%'||cp.selector||'%')
        AND (j.status IN ('paused','failed') OR j.last_error<>'')),
      EXISTS(SELECT FROM crawl_checkpoints cp JOIN jobs j ON j.checkpoint_id=cp.id WHERE cp.topic_id=1 AND cp.source='acl' AND cp.path_kind='volume' AND r.ids->>'acl' LIKE cp.selector||'.%' AND j.status='done'
        AND NOT EXISTS(SELECT FROM crawl_rejections b WHERE b.checkpoint_id=cp.id)),r.venue,
      coalesce(j.stage,'') FROM refs r LEFT JOIN discovered d ON d.item_key=r.item_key
      LEFT JOIN topic_memberships m ON m.topic_id=1 AND m.paper_id=d.ids[1] LEFT JOIN visible vs ON vs.paper_id=m.paper_id
      LEFT JOIN screening_jobs j ON (j.topic_id,j.paper_id)=(m.topic_id,m.paper_id) ORDER BY r.item_key`
	rows, err := tx.QueryContext(ctx, sqlText, q.args...)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var x ComparedItem
		var expected, machine []byte
		var ids pq.StringArray
		var year int
		var visible, titleMatch, covered, interrupted, complete bool
		var venue, stage string
		if err = rows.Scan(&x.Key, &x.Title, &expected, &year, &ids, &machine, &visible, &titleMatch, &covered, &interrupted, &complete, &venue, &stage); err != nil {
			rows.Close()
			return rep, err
		}
		if err = json.Unmarshal(expected, &x.Expected); err != nil {
			rows.Close()
			return rep, err
		}
		rep.Totals.All++
		switch {
		case year != 0 && (year < since || year > until):
			x.Reason = "范围外"
		case len(ids) == 1:
			x.Paper = ids[0]
			rep.Totals.Found++
			x.Reason = "已找到"
			if !visible {
				x.Reason = "已找到但被当前筛选隐藏"
			}
			var v catalog.Verdict
			if err = json.Unmarshal(machine, &v); err != nil {
				rows.Close()
				return rep, err
			}
			if v.Status != "" && stage == "done" {
				x.Actual = v.Status
				compare := func(k string, eq bool) {
					a := rep.Totals.Agreement[k]
					a.Compared++
					if eq {
						a.Equal++
					} else {
						x.Differences = append(x.Differences, k)
					}
					rep.Totals.Agreement[k] = a
				}
				if statuses := acceptable(x.Expected); len(statuses) > 0 {
					compare("status", slices.Contains(statuses, v.Status))
				}
				for k, vs := range v.Facets {
					if want := x.Expected[k]; len(want) > 0 {
						a, b := slices.Clone(want), slices.Clone(vs)
						slices.Sort(a)
						slices.Sort(b)
						compare(k, slices.Equal(a, b))
					}
				}
			}
		case len(ids) > 1 || titleMatch:
			x.Reason = "标识归并差异"
		case interrupted:
			x.Reason = "采集中断待补"
		case complete:
			x.Reason = "来源未收录（已查指定卷）"
		case !covered && strings.TrimSpace(venue) != "":
			x.Reason = "载体清单未覆盖"
		default:
			x.Reason = "待查"
		}
		if x.Reason != "范围外" {
			rep.Totals.Eligible++
		}
		rep.Totals.Reasons[x.Reason]++
		if c.Reason == "" || x.Reason == c.Reason || (c.Reason == "分类分歧" && len(x.Differences) > 0) {
			if rep.Matching >= c.Offset && len(rep.Items) < 100 {
				rep.Items = append(rep.Items, x)
			}
			rep.Matching++
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return rep, err
	}
	input, _ := json.Marshal(c.Search)
	// A snapshot only needs to recognize the same filters. Guest tags stay out of the saved report.
	filters := fmt.Sprintf("\"%x\"", sha256.Sum256(input))
	var previous []byte
	err = tx.QueryRowContext(ctx, "SELECT totals FROM reference_runs WHERE set_id=$1 AND filters=$2 ORDER BY id DESC LIMIT 1", setID, string(filters)).Scan(&previous)
	if err == nil {
		if err = json.Unmarshal(previous, &rep.Previous); err != nil {
			return rep, err
		}
	} else if err != sql.ErrNoRows {
		return rep, err
	}
	if c.Save {
		total, _ := json.Marshal(rep.Totals)
		_, err = tx.ExecContext(ctx, "INSERT INTO reference_runs(id,set_id,filters,totals) VALUES($1,$2,$3,$4)", s.IDs.Generate().Int64(), setID, string(filters), string(total))
		if err != nil {
			return rep, err
		}
	}
	return rep, tx.Commit()
}
