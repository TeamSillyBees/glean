package boot_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teamsillybees/glean/internal/catalog"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/screen"
	"github.com/teamsillybees/glean/internal/store"
	"github.com/teamsillybees/glean/internal/worker"
)

func TestUpgrade012BiomedicalTopics(t *testing.T) {
	s := testStore(t, func(db *sql.DB) {
		execSQL(t, db, "CREATE TABLE glean_migrations(name text PRIMARY KEY,applied_at timestamptz DEFAULT now())")
		files, err := filepath.Glob("../store/migrations/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range files {
			name := filepath.Base(p)
			if name[:3] > "012" {
				break
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, db, string(b))
			execSQL(t, db, "INSERT INTO glean_migrations(name) VALUES($1)", "migrations/"+name)
		}
		execSQL(t, db, `INSERT INTO users VALUES(1,'reader','reader','','');
			INSERT INTO venues(id,name,kind,issns) VALUES(35,'Computers &amp; Education','journal',ARRAY['0360-1315']);
			INSERT INTO user_saved_views VALUES(1,'近期','{"sort":"published"}',now());
			INSERT INTO papers(id) VALUES(31);
			INSERT INTO paper_identifiers VALUES('doi','10.1234/existing',31,true);
			INSERT INTO topic_memberships(topic_id,paper_id,manual) VALUES(1,31,true);
			UPDATE screening_jobs SET status='done' WHERE paper_id=31;
			INSERT INTO crawl_checkpoints(id,topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since,cursor_value)
				VALUES(10,1,'pubmed','query','existing','backfill','2025-01-01','2025-01-31','2025-01-01','100');
			INSERT INTO jobs(id,checkpoint_id,status,last_error) VALUES(10,10,'failed','PubMed 单次检索超过 9,999 条，请拆分日期范围')`)
	})
	countSQL(t, s.DB, "SELECT count(*) FROM topics WHERE slug IN ('biomed-ai','biomed-worldmodel') AND backfill_from='2025-01-01' AND screening_rule<>''", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM user_saved_views WHERE topic_id=1 AND name='近期'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM venues WHERE id=35 AND name='Computers & Education' AND cardinality(issns)=2", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships WHERE paper_id=31 AND manual", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM jobs JOIN crawl_checkpoints c ON c.id=checkpoint_id WHERE status='queued' AND cursor_value='100'", 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/efetch.fcgi"):
			fmt.Fprint(w, "<PubmedArticleSet><PubmedArticle><MedlineCitation><PMID>42</PMID></MedlineCitation></PubmedArticle></PubmedArticleSet>")
		case strings.Contains(q.Get("term"), "1:1073741824[uid]"):
			fmt.Fprint(w, `{"esearchresult":{"count":"1","idlist":["42"]}}`)
		case strings.Contains(q.Get("term"), "1073741825:2147483647[uid]"):
			fmt.Fprint(w, `{"esearchresult":{"count":"0","idlist":[]}}`)
		default:
			if q.Get("retstart") != "100" || q.Get("maxdate") != "2025/01/31" {
				t.Error("旧任务未保留月份或翻页位置")
			}
			fmt.Fprint(w, `{"esearchresult":{"count":"12000","idlist":["42"]}}`)
		}
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	crawler := worker.Worker{Store: s, Sources: collect.Registry(collect.Config{Client: &http.Client{Transport: routeTo{target, up.Client().Transport}}})}
	for range 3 {
		execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='pubmed'")
		if worked, err := crawler.Step(t.Context(), "backfill"); err != nil || !worked {
			t.Fatal("旧 PubMed 任务未能续页", err)
		}
	}
	countSQL(t, s.DB, "SELECT count(*) FROM jobs JOIN crawl_checkpoints c ON c.id=checkpoint_id WHERE checkpoint_id=10 AND status='done' AND pages=3 AND records=1 AND cursor_value=''", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM venues WHERE name='Nature Reviews Genetics' AND cardinality(issns)>0 AND jif>10 AND metric_year=2025 AND metric_source LIKE 'https://%'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM topic_sources s JOIN venues v ON v.id=s.venue_id WHERE s.topic_id<>(SELECT id FROM topics WHERE slug='llm-agent') AND s.enabled AND v.name='ICML' AND s.edition_year=2025", 2)
	v, err := s.Personal(t.Context(), 1)
	if err != nil || len(v.Views) != 1 || v.Views[0].Topic != "llm-agent" {
		t.Fatal("旧视图归属错误", err)
	}
	for _, topic := range []string{"biomed-ai", "biomed-worldmodel"} {
		var b []byte
		var schema catalog.Schema
		if err := s.DB.QueryRow("SELECT facet_schema FROM topics WHERE slug=$1", topic).Scan(&b); err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal(b, &schema) != nil || !schema.Valid() {
			t.Fatal(topic, "维度配置无效")
		}
		plan := store.PlanOptions{Topic: topic, Source: "pubmed", Mode: "backfill", From: "2025-02-01", To: "2025-02-28"}
		if n, err := s.Plan(t.Context(), plan); err != nil || n != 28 {
			t.Fatal("PubMed 应按日安排完整的二月", n, err)
		}
		if n, err := s.Plan(t.Context(), plan); err != nil || n != 0 {
			t.Fatal("重复安排了已存在的日期窗口", n, err)
		}
	}
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE source='pubmed' AND window_from=window_to", 56)
}

func TestSharedRxivPageAndIndependentScreening(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	const ai, world = "biomed-ai", "biomed-worldmodel"
	requests := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		fmt.Fprint(w, `{"messages":[{"status":"ok","cursor":0,"count":1,"total":1}],"collection":[{"server":"bioRxiv","doi":"10.1101/shared",
			"date":"2025-04-01","title":"Imaging study","version":"1","abstract":"Internal abstract","license":"cc_no","category":"hep-th","published":"10.1234/journal"}]}`)
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	cw := worker.Worker{Store: s, Sources: collect.Registry(collect.Config{Client: &http.Client{Transport: routeTo{target, up.Client().Transport}}})}
	// Schedule the second topic after the first is already finished.
	for _, topic := range []string{ai, world} {
		run(t, "plan", "-topic", topic, "-source", "biorxiv", "-from", "2025-04-01", "-to", "2025-04-01")
		if topic == world {
			execSQL(t, s.DB, "UPDATE source_slots SET available_at='2100-01-01 00:00:00+00' WHERE source='biorxiv'")
		}
		if worked, err := cw.Step(ctx, "backfill"); err != nil || !worked {
			t.Fatal(topic, err)
		}
	}
	if requests != 1 {
		t.Fatal("重复请求共享目录", requests)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM source_slots WHERE source='biorxiv' AND claim_id IS NULL AND available_at='2100-01-01 00:00:00+00'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE status='done'", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM papers", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM source_observations", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_hits", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE stage='L1'", 2)
	var id int64
	if err := s.DB.QueryRow("SELECT id FROM papers").Scan(&id); err != nil {
		t.Fatal(err)
	}
	d, err := s.Detail(ctx, ai, id)
	if err != nil || d.PublicationStatus != "预印本" || string(d.Abstract) != "{}" || d.Observations[0].Abstract != "" {
		t.Fatal("受限摘要或预印本状态错误", err)
	}

	sw := biomedicalScreen(t, s)
	for {
		execSQL(t, s.DB, "UPDATE model_rate SET next_call=now()")
		work, err := sw.Step(ctx, "backfill")
		if err != nil {
			t.Fatal(err)
		}
		if !work {
			break
		}
	}
	countSQL(t, s.DB, "SELECT count(*) FROM screening_evaluations WHERE stage IN ('L1','L2','L3')", 6)
	countSQL(t, s.DB, "SELECT count(*) FROM adjudication_cards WHERE NOT resolved", 2)
	execSQL(t, s.DB, "INSERT INTO users VALUES(1,'editor','maintainer','','')")
	if err := s.Decide(ctx, ai, id, 1, store.Decision{Adopt: true}); err != nil {
		t.Fatal(err)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM human_decisions", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM adjudication_cards WHERE NOT resolved", 1)
	for _, tc := range []struct {
		topic, key, value, status string
		want                      int
	}{
		{ai, "ai_leadership", "主导", "预印本候选", 1}, {world, "roles", "邻近任务与静态指标", "待核实", 1}, {world, "ai_leadership", "主导", "", 0},
	} {
		r, e := s.Search(ctx, store.SearchRequest{Topic: tc.topic, Filters: store.Filters{Include: map[string][]string{tc.key: {tc.value}}}})
		if e != nil || r.Total != tc.want || (tc.want > 0 && (r.Papers[0].Status != tc.status || r.Counts[tc.key][tc.value] != 1)) {
			t.Fatal("跨主题筛选或计数错误", tc, e)
		}
	}
	// A later revision and its explicitly linked journal publication enter through a different scope.
	run(t, "plan", "-topic", world, "-source", "biorxiv", "-from", "2025-04-02", "-to", "2025-04-02")
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now()")
	j, e := s.Claim(ctx, "")
	if e != nil || j == nil {
		t.Fatal(e)
	}
	v2 := collect.Record{Key: "10.1101/shared", Version: "v2", IDs: []collect.Identifier{{Type: "doi", Value: "10.1101/shared"}}, Bibliography: collect.Bibliography{Title: "Revised imaging study", PreprintDate: "2025-04-02", Published: "2025-04-02", Venue: "bioRxiv"}, Raw: json.RawMessage(`{"version":2}`)}
	if e = s.Complete(ctx, j, collect.Page{Records: []collect.Record{v2}}); e != nil {
		t.Fatal(e)
	}
	run(t, "plan", "-topic", world, "-source", "pubmed", "-from", "2025-04-02", "-to", "2025-04-02")
	j, e = s.Claim(ctx, "")
	if e != nil || j == nil {
		t.Fatal(e)
	}
	formal := collect.Record{Key: "123", IDs: []collect.Identifier{{Type: "pmid", Value: "123"}, {Type: "doi", Value: "10.1234/journal"}}, Bibliography: collect.Bibliography{Title: "Published study", PrintDate: "2025-04"}, Raw: json.RawMessage(`{"pmid":"123"}`)}
	if e = s.Complete(ctx, j, collect.Page{Records: []collect.Record{formal}}); e != nil {
		t.Fatal(e)
	}
	d, e = s.Detail(ctx, ai, id)
	if e != nil || d.Title != v2.Title || d.PreprintDate != "2025-04-01" || d.Published != "2025-04-01" || len(d.Observations) != 2 || len(d.Related) != 1 || d.Assessment["manual"] != true {
		t.Fatal("修订、最早公开日期、转正关联或人工结论错误", e)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM related_papers", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs j JOIN topics t ON t.id=j.topic_id WHERE t.slug='biomed-worldmodel' AND stage='L1' AND status='queued'", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs j JOIN topics t ON t.id=j.topic_id WHERE t.slug='biomed-ai' AND status='done'", 1)
	if e = s.Correct(ctx, id, 1, store.Correction{Field: "title", Value: json.RawMessage(`"Corrected study"`), Reason: "核对原题"}); e != nil {
		t.Fatal(e)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM field_resolutions", 1)
	other, e := s.Detail(ctx, world, id)
	if e != nil || other.Title != "Corrected study" || other.Assessment["manual"] != false {
		t.Fatal("共享纠错与独立判读错误", e)
	}
}

func biomedicalScreen(t *testing.T, s *store.Store) screen.Worker {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jev" {
			fmt.Fprint(w, `{"model":"test-jev","answers":{"relevance":{"type":"choice","choice":"related","probabilities":{"related":1,"outside":0,"adjacent":0},"confidence":1},"insufficient":{"type":"noul","noul":0}}}`)
			return
		}
		var req struct{ Messages []struct{ Content string } }
		var state struct {
			Schema catalog.Schema
			Topic  string
			Rule   string `json:"screening_rule"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &state) != nil || state.Rule == "" {
			t.Error("缺少主题判读口径")
			return
		}
		v := state.Schema.Pending("预印本候选")
		if state.Topic == "生物医学 AI" {
			v.Facets["ai_leadership"] = []string{"主导"}
		} else {
			v.Status = "邻近工作或方法对照"
			v.Facets["roles"] = []string{"邻近任务与静态指标"}
		}
		v.TitleZH = "影像研究"
		v.Summary = "比较两种成像方法"
		v.Card = &catalog.Card{Reason: "需核对方法", For: "研究对象涉及影像", Against: "主题中的作用未明", Check: "方法部分"}
		b, _ := json.Marshal(v)
		json.NewEncoder(w).Encode(map[string]any{"model": "test-terra", "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(b)}}}})
	}))
	t.Cleanup(up.Close)
	p := screen.Provider{URL: up.URL + "/jev", Key: "test", Model: "test", RPM: 10000, Calls: 100, Tokens: 1000000}
	q := p
	q.URL = up.URL + "/terra"
	return screen.Worker{Store: s, Config: screen.Config{Client: up.Client(), Jev: p, Terra: q, BackfillPercent: 80}}
}

func TestL1ReconsidersNewDisciplineAndTarget(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	ingest := func(source, kind string, records ...collect.Record) {
		t.Helper()
		var selector string
		if err := s.DB.QueryRow(`SELECT selector FROM topic_sources WHERE topic_id=1 AND source=$1 AND path_kind=$2 AND enabled
			AND (edition_year IS NULL OR edition_year=2025) ORDER BY selector LIMIT 1`, source, kind).Scan(&selector); err != nil {
			t.Fatal(err)
		}
		run(t, "plan", "-source", source, "-selector", selector, "-from", "2025-04-01", "-to", "2025-04-01")
		job, err := s.Claim(ctx, "backfill")
		if err != nil || job == nil || job.Scope.Source != source {
			t.Fatal("未取得指定来源任务", source, err)
		}
		if err := s.Complete(ctx, job, collect.Page{Records: records}); err != nil {
			t.Fatal(err)
		}
	}
	record := func(id string) collect.Record {
		return collect.Record{Key: id, IDs: []collect.Identifier{{Type: "doi", Value: id}},
			Bibliography: collect.Bibliography{Title: id, Venue: "ACL", Categories: []string{"hep-th"}}, Raw: json.RawMessage(`{}`)}
	}
	cross := record("10.1234/cross-disciplinary")
	volume := record("10.1234/target-volume")
	ingest("arxiv", "query", cross, volume)
	sw := screen.Worker{Store: s}
	step := func() {
		t.Helper()
		if worked, err := sw.Step(ctx, "backfill"); err != nil || !worked {
			t.Fatal("未执行学科分流", err)
		}
	}
	step()
	step()
	countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships WHERE inclusion_status='明确非主题'", 2)
	all, err := s.Search(ctx, store.SearchRequest{Filters: store.Filters{Preset: "all"}})
	if err != nil || all.Total != 2 {
		t.Fatal("全部走查丢失分流记录", err)
	}
	cross.Categories = []string{"cs.AI"}
	ingest("openalex", "query", cross)
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE fields->'categories' ?& ARRAY['cs.AI','hep-th']", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE stage='L1' AND status='queued'", 1)
	// Use an existing target designation and unchanged bibliographic fields.
	execSQL(t, s.DB, "UPDATE topic_sources SET enabled=(selector='2025.acl-short') WHERE topic_id=1 AND source='acl'")
	ingest("acl", "volume", volume)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE stage='L1' AND status='queued'", 2)
	step()
	step()
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE stage='L2'", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_evaluations WHERE stage='L1' AND result ? 'reason'", 4)
}

func TestBiomedicalArchivedReports(t *testing.T) {
	if exec.Command("git", "cat-file", "-e", "8ddb861^{commit}").Run() != nil {
		t.Skip("需要历史 Git 对象")
	}
	s := testStore(t)
	for _, tc := range []struct {
		topic                string
		all, eligible, found int
	}{{"biomed-worldmodel", 4037, 4031, 0}, {"biomed-ai", 31399, 31398, 12000}} {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		set, e := s.LoadHistorical(ctx, tc.topic)
		cancel()
		if e != nil || set.Items != tc.all {
			t.Fatal(tc.topic, set.Items, e)
		}
		t.Logf("%s 载入 %d 条用时 %v", tc.topic, set.Items, time.Since(start))
		if tc.found > 0 {
			countSQL(t, s.DB, "SELECT count(*) FROM reference_items WHERE ids ? 'issn'", 24538)
			countSQL(t, s.DB, `SELECT count(*) FROM reference_items i JOIN venues v ON v.id=glean_venue_id(i.ids->>'issn')
				WHERE i.venue LIKE 'Europace :%' AND v.name='Europace'`, 111)
			// Populate a partially rediscovered catalogue. Imported historical papers alone must not count.
			execSQL(t, s.DB, `CREATE TEMP TABLE compared_papers ON COMMIT DROP AS
				SELECT row_number() OVER(ORDER BY item_key) id,title,ids->>'doi' doi FROM reference_items
				WHERE ids->>'doi'<>'' AND year IN (2025,2026) AND set_id=(SELECT r.id FROM reference_sets r JOIN topics t ON t.id=r.topic_id WHERE t.slug='biomed-ai') ORDER BY item_key LIMIT 12000;
				INSERT INTO papers(id,fields) SELECT id,jsonb_build_object('title',title) FROM compared_papers;
				INSERT INTO topic_memberships(topic_id,paper_id,machine) SELECT t.id,p.id,'{"status":"正式纳入","facets":{"ai_leadership":["主导"]}}'
					FROM topics t CROSS JOIN compared_papers p WHERE t.slug='biomed-ai';
				UPDATE screening_jobs SET stage='done',status='done';
				INSERT INTO paper_identifiers(id_type,id_value,paper_id) SELECT 'doi',doi,id FROM compared_papers;
				INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,source_rank,raw,raw_digest)
					SELECT id,id,'pubmed',id::text,'','{}',1,'{}','x' FROM compared_papers;
				INSERT INTO crawl_checkpoints(id,topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since)
					SELECT 1,t.id,'pubmed','query',s.selector,'backfill','2025-04-01','2025-04-01','2025-01-01'
					FROM topics t JOIN topic_sources s ON s.topic_id=t.id WHERE t.slug='biomed-ai' AND s.source='pubmed';
				INSERT INTO jobs(id,checkpoint_id,status) VALUES(1,1,'done');
				INSERT INTO crawl_hits SELECT 1,id FROM compared_papers;
				ANALYZE papers; ANALYZE topic_memberships; ANALYZE paper_identifiers; ANALYZE source_observations; ANALYZE crawl_hits;`)
		}
		ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
		start = time.Now()
		r, e := s.Compare(ctx, set.ID, store.Comparison{Search: store.SearchRequest{Topic: tc.topic}})
		cancel()
		if e != nil || r.Totals.Eligible != tc.eligible || r.Totals.Found != tc.found || len(r.Items) != 100 {
			t.Fatal(tc.topic, r.Totals, e)
		}
		if tc.found > 0 && (r.Totals.Agreement["ai_leadership"].Compared == 0 || r.Totals.Agreement["status"].Compared == 0) {
			t.Fatal("历史判读未进入对照分母", r.Totals)
		}
		t.Logf("%s 报表独立找回 %d 条，用时 %v", tc.topic, r.Totals.Found, time.Since(start))
	}
}
