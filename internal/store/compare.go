package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/catalog"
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
	if labels := e["inclusion_status"]; len(labels) == 1 {
		switch labels[0] {
		case "正式纳入", "预印本候选", "发表门槛之外":
			return labels
		case "邻近工作（已区分）":
			return []string{"邻近工作或方法对照"}
		case "明确非主题（已审保留）":
			return []string{"明确非主题"}
		case "背景报道（非研究论文）", "撤回/撤稿记录":
			return []string{"撤稿或非研究背景"}
		}
		return nil
	}
	if collection := e["collection"]; len(collection) == 1 {
		switch collection[0] {
		case "正式纳入", "预印本候选":
			return collection
		case "范围外":
			if slices.Contains(e["topic_status"], "文类范围外（未核读内容）") && len(e["paper_type"]) == 1 {
				switch e["paper_type"][0] {
				case "新闻/评论", "医学新闻访谈", "新闻", "关注声明", "患者科普", "播客访谈":
					return []string{"撤稿或非研究背景"}
				}
			}
			if slices.Contains(e["topic_status"], "主题范围外已核") || slices.Contains(e["topic_status"], "主题范围外（科学片段核读）") || slices.Equal(e["biomedical_domains"], []string{"非生物医学"}) {
				return []string{"明确非主题"}
			}
			if slices.Contains(e["venue_passes_threshold"], "false") {
				return []string{"发表门槛之外"}
			}
			if len(e["display_scope"]) == 1 {
				switch e["display_scope"][0] {
				case "期刊 · JIF 4–10", "期刊 · JIF < 4", "会议 · CCF B", "会议 · CCF C":
					return []string{"发表门槛之外"}
				}
			}
		}
		return nil
	}
	// The historical label combined two results. Preserve that granularity in the comparison.
	if slices.Contains(e["topic_status"], "范围外／方法对照") {
		return []string{"明确非主题", "邻近工作或方法对照"}
	}
	if !slices.Contains(e["topic_status"], "已核相关或参考") {
		return nil
	}
	eligibility := e[publicationEligibilityKey]
	if len(eligibility) == 0 {
		eligibility = e["eligibility"] // Stored by earlier historical imports.
	}
	for _, v := range eligibility {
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

func (x *ComparedItem) compareVerdict(v catalog.Verdict, dimensions []catalog.Dimension, agreement map[string]Agreement) {
	x.Actual = v.Status
	record := func(key string, equal bool) {
		a := agreement[key]
		a.Compared++
		if equal {
			a.Equal++
		} else {
			x.Differences = append(x.Differences, key)
		}
		agreement[key] = a
	}
	if statuses := acceptable(x.Expected); len(statuses) > 0 {
		record("status", slices.Contains(statuses, v.Status))
	}
	if v.Status == "明确非主题" {
		return
	}
	for _, d := range dimensions {
		want, got := x.Expected[d.Key], v.Facets[d.Key]
		if len(want) == 0 || len(got) == 0 || slices.Contains(want, d.Pending) || slices.Contains(got, d.Pending) {
			continue
		}
		a, b := slices.Clone(want), slices.Clone(got)
		slices.Sort(a)
		slices.Sort(b)
		record(d.Key, slices.Equal(a, b))
	}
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
	var since, until int
	var topicID int64
	var rawSchema []byte
	search := c.Search
	if err = tx.QueryRowContext(ctx, `SELECT t.id,t.slug,t.facet_schema,extract(year from t.backfill_from)::int,extract(year from current_date)::int
       FROM reference_sets s JOIN topics t ON t.id=s.topic_id WHERE s.id=$1 AND ($2='' OR t.slug=$2)`, setID, search.Topic).Scan(&topicID, &search.Topic, &rawSchema, &since, &until); err != nil {
		return rep, err
	}
	var schema catalog.Schema
	if err = json.Unmarshal(rawSchema, &schema); err != nil {
		return rep, err
	}
	base, q, err := filterSQL(search, "")
	if err != nil {
		return rep, err
	}
	topic := q.arg(topicID)
	sqlText := `WITH visible AS MATERIALIZED (SELECT w.paper_id ` + base + `),
    items AS MATERIALIZED (SELECT * FROM reference_items WHERE set_id=` + q.arg(setID) + `),
    names AS MATERIALIZED (SELECT venue,issn,coalesce(glean_venue_id(nullif(issn,'')),glean_venue_id(nullif(venue,'')),0) venue_id
        FROM (SELECT DISTINCT venue,coalesce(ids->>'issn','') issn FROM items) n),
    refs AS MATERIALIZED (SELECT r.*,n.venue_id,coalesce(regexp_replace(r.ids->>'acl','[.][^.]+$',''),'') acl_volume,
        coalesce(nullif(r.year,0),substring(r.ids->>'acl' FROM '^([0-9]{4})[.]')::int,0) scope_year,
        CASE WHEN r.ids ? 'arxiv' OR starts_with(r.ids->>'doi','10.48550/arxiv.') THEN 'arxiv'
            WHEN lower(btrim(r.venue)) ~ '^biorxiv\M' OR r.link ~* '^https?://(www[.])?biorxiv[.]org/' THEN 'biorxiv'
            WHEN lower(btrim(r.venue)) ~ '^medrxiv\M' OR r.link ~* '^https?://(www[.])?medrxiv[.]org/' THEN 'medrxiv'
            WHEN lower(btrim(r.venue))='arxiv' THEN 'arxiv' END preprint_source
        FROM items r JOIN names n ON n.venue=r.venue AND n.issn=coalesce(r.ids->>'issn','')),
    routes AS (SELECT DISTINCT venue_id,acl_volume,scope_year FROM refs WHERE scope_year BETWEEN ` + q.arg(since) + ` AND ` + q.arg(until) + `
        AND (SELECT backfill_from<=current_date FROM topics WHERE id=` + topic + `)),
    enabled AS MATERIALIZED (SELECT * FROM topic_sources WHERE topic_id=` + topic + ` AND enabled),
    runs AS MATERIALIZED (
        SELECT cp.*,j.status,` + interruptedJob + ` interrupted,
            EXISTS(SELECT FROM crawl_rejections b WHERE b.checkpoint_id=cp.id) rejected
        FROM crawl_checkpoints cp JOIN enabled s USING(topic_id,source,path_kind,selector) JOIN jobs j ON j.checkpoint_id=cp.id
        WHERE cp.venue_id IS NOT DISTINCT FROM s.venue_id),
    selector_checks AS (
        SELECT r.venue_id,r.acl_volume,r.scope_year,s.source,s.selector,bool_or(c.interrupted) interrupted,
            bool_or(c.id IS NOT NULL AND (c.status<>'done' OR c.rejected)) incomplete,
            CASE WHEN s.path_kind='volume' THEN count(*) FILTER (WHERE c.status='done')>0
                ELSE coalesce(range_agg(daterange(c.window_from,c.window_to,'[]')) FILTER (WHERE c.status='done' AND c.basis='published')
                    @> daterange(greatest(make_date(r.scope_year,1,1),(SELECT backfill_from FROM topics WHERE id=` + topic + `)),
                        least(make_date(r.scope_year,12,31),current_date),'[]'),false) END checked
        FROM routes r JOIN enabled s ON s.path_kind IN ('volume','issn') AND (s.edition_year IS NULL OR s.edition_year=r.scope_year)
            AND CASE WHEN s.source='acl' AND r.acl_volume<>'' THEN s.selector=r.acl_volume ELSE s.venue_id=r.venue_id END
        LEFT JOIN runs c ON (c.source,c.path_kind,c.selector)=(s.source,s.path_kind,s.selector)
            AND r.scope_year BETWEEN extract(year FROM c.window_from) AND extract(year FROM c.window_to)
        GROUP BY r.venue_id,r.acl_volume,r.scope_year,s.source,s.path_kind,s.selector),
    source_checks AS (
        SELECT venue_id,acl_volume,scope_year,source,bool_and(checked) checked,bool_or(incomplete) incomplete,bool_or(interrupted) interrupted
        FROM selector_checks GROUP BY venue_id,acl_volume,scope_year,source),
    coverage AS MATERIALIZED (
        SELECT venue_id,acl_volume,scope_year,bool_or(checked) AND NOT bool_or(incomplete) complete,bool_or(interrupted) interrupted
        FROM source_checks GROUP BY venue_id,acl_volume,scope_year),
    query_gaps AS (SELECT DISTINCT generate_series(extract(year FROM window_from)::int,extract(year FROM window_to)::int) scope_year,
        CASE WHEN path_kind='feed' THEN source ELSE '' END feed
        FROM runs WHERE path_kind IN ('query','feed') AND interrupted),
    preprints AS (SELECT DISTINCT source FROM enabled WHERE path_kind IN ('query','feed') AND source IN ('arxiv','biorxiv','medrxiv')),
    independent AS MATERIALIZED (
        SELECT p.id,p.title FROM papers p JOIN topic_memberships m ON m.paper_id=p.id
        WHERE m.topic_id=` + topic + ` AND p.merged_into IS NULL AND EXISTS(
            SELECT FROM source_observations o JOIN crawl_hits h ON h.observation_id=o.id
            JOIN crawl_checkpoints cp ON cp.id=h.checkpoint_id
            WHERE o.paper_id=p.id AND o.source<>'history' AND cp.topic_id=m.topic_id)),
    hits AS (
      SELECT r.item_key,i.paper_id FROM refs r CROSS JOIN LATERAL jsonb_each_text(r.ids-'issn') k JOIN paper_identifiers i ON (i.id_type,i.id_value)=(k.key,k.value) AND i.independently_seen
      UNION SELECT r.item_key,o.paper_id FROM refs r JOIN source_observations o ON o.link=r.link AND r.link<>'' AND o.source<>'history' AND o.paper_id IS NOT NULL
    ), discovered AS MATERIALIZED (SELECT h.item_key,array_agg(DISTINCT h.paper_id) ids FROM hits h JOIN independent p ON p.id=h.paper_id GROUP BY h.item_key)
    SELECT r.item_key,r.title,r.expected,r.scope_year,coalesce(d.ids,'{}'),coalesce(m.machine,'{}'),vs.paper_id IS NOT NULL,
      matched_title.title IS NOT NULL,
      cv.scope_year IS NOT NULL OR preprints.source IS NOT NULL,
      coalesce(cv.interrupted,false) OR feed_gap.scope_year IS NOT NULL
        OR ((cv.scope_year IS NULL OR r.preprint_source IS NOT NULL OR btrim(r.venue)='预印本') AND gap.scope_year IS NOT NULL),
      coalesce(cv.complete,false),coalesce(nullif(btrim(r.venue),''),r.ids->>'issn',r.preprint_source,''),
      coalesce(j.stage,'') FROM refs r LEFT JOIN discovered d ON d.item_key=r.item_key
      LEFT JOIN (SELECT DISTINCT lower(title) title FROM independent WHERE title<>'') matched_title ON matched_title.title=lower(r.title)
      LEFT JOIN preprints ON preprints.source=r.preprint_source
      LEFT JOIN coverage cv USING(venue_id,acl_volume,scope_year)
      LEFT JOIN query_gaps gap ON gap.scope_year=r.scope_year AND gap.feed=''
      LEFT JOIN query_gaps feed_gap ON feed_gap.scope_year=r.scope_year AND feed_gap.feed=r.preprint_source
      LEFT JOIN topic_memberships m ON m.topic_id=` + topic + ` AND m.paper_id=d.ids[1] LEFT JOIN visible vs ON vs.paper_id=m.paper_id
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
				x.compareVerdict(v, schema.Dimensions, rep.Totals.Agreement)
			}
		case len(ids) > 1 || titleMatch:
			x.Reason = "标识归并差异"
		case interrupted:
			x.Reason = "采集中断待补"
		case complete:
			x.Reason = "来源未收录（已查指定卷/期）"
		case !covered && year != 0 && strings.TrimSpace(venue) != "":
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
	// Personal filters are account-specific. Keep the existing key for guest reports.
	if search.UserID != 0 {
		input = append(input, fmt.Sprintf("/%d", search.UserID)...)
	}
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
