package boot_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/teamsillybees/glean/internal/store"
)

func TestResolveOnlyDisputedFields(t *testing.T) {
	s := testStore(t)
	execSQL(t, s.DB, `INSERT INTO papers(id) VALUES(101);
		INSERT INTO topic_memberships(topic_id,paper_id) VALUES(1,101);
		INSERT INTO users VALUES(102,'editor','maintainer','','');
		INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,source_rank,raw,raw_digest) VALUES
		(1,101,'acl','a','','{"venue":"ACL","published":"2025-07","online_date":"2025-07"}',1,'{}','a'),
		(2,101,'crossref','b','','{"venue":"Proceedings of the 63rd Annual Meeting of the Association for Computational Linguistics","published":"2025-07-31","online_date":"2025-07-31","print_date":"2025-08"}',1,'{}','b'),
		(3,101,'arxiv','c','','{"venue":"arXiv","published":"2025-02","preprint_date":"2025-02"}',1,'{}','c');
		SELECT glean_refresh_paper(101)`)
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE id=101 AND NOT has_field_conflict AND canonical_venue='ACL'", 1)
	execSQL(t, s.DB, `UPDATE source_observations SET fields=fields || '{"venue":"ICLR 2025 Poster","online_date":"2025-06","published":"2025-06"}' WHERE id=2;
		SELECT glean_refresh_paper(101)`)
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE conflict_fields=ARRAY['online_date','venue']", 1)
	correct := func(field, value string) {
		t.Helper()
		raw, _ := json.Marshal(value)
		if err := s.Correct(t.Context(), 101, 102, store.Correction{Field: field, Value: raw, Reason: "核对原始目录"}); err != nil {
			t.Fatal(err)
		}
	}
	correct("online_date", "2025-07")
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE has_field_conflict AND conflict_fields=ARRAY['venue']", 1)
	correct("venue", "ACL")
	d, err := s.Detail(t.Context(), store.DefaultTopic, 101)
	if err != nil || d.Conflict || d.Published != "2025-07" || d.OnlineDate != "2025-07" || d.PreprintDate != "2025-02" || d.PrintDate != "2025-08" || d.PublicationStatus != "正式见刊" {
		t.Fatal("纠错后的详情日期或冲突状态错误", d.Published, err)
	}
	for _, tc := range []struct {
		from, to string
		want     int
	}{{"2025-06-01", "2025-06-30", 0}, {"2025-07-01", "2025-07-31", 1}} {
		result, err := s.Search(t.Context(), store.SearchRequest{Filters: store.Filters{From: tc.from, To: tc.to}})
		if err != nil || result.Total != tc.want || (tc.want == 1 && result.Papers[0].Published != d.Published) {
			t.Fatalf("%s 至 %s 的列表与详情日期不符，篇数 %d，错误 %v", tc.from, tc.to, result.Total, err)
		}
	}
	correct("venue", "TKDE")
	countSQL(t, s.DB, "SELECT count(*) FROM workbench_rows WHERE paper_id=101 AND canonical_venue='IEEE Transactions on Knowledge and Data Engineering' AND scope LIKE '期刊 · JIF%'", 1)
	correct("published", "2025-07-10")
	correct("print_date", "2025-09")
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE id=101 AND published='2025-07-10' AND fields->>'print_date'='2025-09'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM source_observations WHERE id=2 AND fields->>'online_date'='2025-06'", 1)
}

func TestCorrectedPrintAndPreprintDates(t *testing.T) {
	s := testStore(t)
	execSQL(t, s.DB, `INSERT INTO users VALUES(1,'editor','maintainer','','')`)
	for i, tc := range []struct{ source, fields, field, value, published string }{
		{"crossref", `{"venue":"TKDE","published":"2025-05","print_date":"2025-05"}`, "print_date", "2025-06", "2025-06"},
		{"arxiv", `{"venue":"arXiv","published":"2025-03","preprint_date":"2025-03"}`, "preprint_date", "2025-02", "2025-02"},
		{"dblp", `{"venue":"ACL","published":"2025-07"}`, "preprint_date", "2025-02", "2025-07"},
	} {
		id := int64(i + 1)
		execSQL(t, s.DB, "INSERT INTO papers(id) VALUES($1)", id)
		execSQL(t, s.DB, `INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,source_rank,raw,raw_digest)
			VALUES($1,$1,$2,'test','',$3,1,'{}','a')`, id, tc.source, tc.fields)
		raw, _ := json.Marshal(tc.value)
		if err := s.Correct(t.Context(), id, 1, store.Correction{Field: tc.field, Value: raw, Reason: "核对原始日期"}); err != nil {
			t.Fatal(err)
		}
		d, err := s.Detail(t.Context(), store.DefaultTopic, id)
		if err != nil || d.Published != tc.published {
			t.Errorf("%s 修正后发表日期 %q，期望 %q，错误 %v", tc.source, d.Published, tc.published, err)
		}
	}
}

func TestSideVenuesAndUnregisteredConflicts(t *testing.T) {
	s := testStore(t)
	const special = "特殊轨道或指标待核"
	execSQL(t, s.DB, "INSERT INTO venues(id,name,kind,aliases,ccf) VALUES(99,'TESTCONF','conference',ARRAY['Test Symposium on Catalogues'],'C')")
	for i, tc := range []struct {
		venue, other, canonical, scope string
		conflict                       bool
	}{
		{"ICLR 2025 Workshop on Graphs", "", "ICLR 2025 Workshop on Graphs", special, false},
		{"Companion Proceedings of the ACM Web Conference 2025", "", "Companion Proceedings of the ACM Web Conference 2025", special, false},
		{"Findings of the Association for Computational Linguistics: ACL 2025", "", "ACL", special, false},
		{"ICLR 2025 Poster", "", "ICLR", "会议 · CCF A", false},
		{"Proceedings of the Test Symposium on Catalogues", "", "TESTCONF", "会议 · CCF C", false},
		{"ACL", "TACL", "ACL", "会议 · CCF A", true},
		{"External Journal", "Other Journal", "External Journal", special, true},
		{"External Journal", "EXTERNAL-JOURNAL", "External Journal", special, false},
		{"The Lancet", "Lancet (London, England)", "Lancet (London, England)", special, false},
		{"The BMJ", "BMJ (Clinical research ed.)", "BMJ (Clinical research ed.)", special, false},
		{"Critical Care", "Critical care (London, England)", "Critical care (London, England)", special, false},
		{"Cell Host and Microbe", "Cell host & microbe", "Cell host & microbe", special, false},
		{"0360-1315", "Computers & Education", "Computers & Education", special, false},
		{"0168-1699", "Computers and Electronics in Agriculture", "Computers and Electronics in Agriculture", special, false},
	} {
		id := i + 1
		execSQL(t, s.DB, "INSERT INTO papers(id) VALUES($1)", id)
		execSQL(t, s.DB, "INSERT INTO topic_memberships(topic_id,paper_id) VALUES(1,$1)", id)
		for _, obs := range []struct{ source, venue string }{{"crossref", tc.venue}, {"pubmed", tc.other}} {
			if obs.venue != "" {
				execSQL(t, s.DB, `INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,source_rank,raw,raw_digest)
					VALUES($1,$2,$3,$4,'',jsonb_build_object('venue',$5::text),1,'{}','a')`,
					s.IDs.Generate().Int64(), id, obs.source, strconv.Itoa(id), obs.venue)
			}
		}
		execSQL(t, s.DB, "SELECT glean_refresh_paper($1)", id)
		var canonical, scope string
		var conflict bool
		err := s.DB.QueryRow("SELECT canonical_venue,scope,has_field_conflict FROM workbench_rows WHERE paper_id=$1", id).Scan(&canonical, &scope, &conflict)
		if err != nil || canonical != tc.canonical || scope != tc.scope || conflict != tc.conflict {
			t.Errorf("%s / %s 得到 %s、%s、冲突 %t，错误 %v", tc.venue, tc.other, canonical, scope, conflict, err)
		}
	}
}

func TestRevisedPreprintDatesAcrossSources(t *testing.T) {
	s := testStore(t)
	for i, source := range []string{"biorxiv", "medrxiv"} {
		pid := i + 1
		execSQL(t, s.DB, "INSERT INTO papers(id) VALUES($1)", pid)
		execSQL(t, s.DB, `INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,version,source_rank,raw,raw_digest)
			SELECT $1::bigint*10+n,$1,src,$1::text,'',jsonb_build_object('published',posted,'preprint_date',posted),ver,1,'{}',digest::bytea
			FROM (VALUES (1,$2::text,'v1','2025-04-01','a'),(2,$2,'v2','2025-04-15','b'),(3,'crossref','','2025-04-01','c')) v(n,src,ver,posted,digest)`, pid, source)
		execSQL(t, s.DB, "SELECT glean_refresh_paper($1)", pid)
		var date, revision string
		var conflict bool
		err := s.DB.QueryRow(`SELECT fields->>'preprint_date',has_field_conflict,
			(SELECT fields->>'preprint_date' FROM source_observations WHERE paper_id=$1 AND version='v2') FROM papers WHERE id=$1`, pid).Scan(&date, &conflict, &revision)
		if err != nil || date != "2025-04-01" || revision != "2025-04-15" || conflict {
			t.Fatal(source, date, revision, conflict, err)
		}
		execSQL(t, s.DB, `UPDATE source_observations SET fields=fields||'{"preprint_date":"2025-03-28"}'
			WHERE paper_id=$1 AND source='crossref'`, pid)
		execSQL(t, s.DB, "SELECT glean_refresh_paper($1)", pid)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE conflict_fields=ARRAY['preprint_date']", 2)
}

func TestSiblingCountsAndTranslatedTitle(t *testing.T) {
	s := testStore(t)
	execSQL(t, s.DB, `INSERT INTO papers(id,fields,canonical_venue,publication_status) VALUES
		(11,'{"title":"Study A_100%"}','ACL','在线发表'),(12,'{"title":"Study B"}','EMNLP','正式见刊'),
		(13,'{"title":"Study C"}','TKDE','在线发表'),(14,'{"title":"Study D"}','EMNLP','预印本');
		INSERT INTO topic_memberships(topic_id,paper_id,facet_tags,review)
		SELECT 1,id,CASE WHEN id=14 THEN ARRAY['task:本体工程'] ELSE ARRAY['task:知识抽取'] END,
			'{"title_zh":"领域内中文题名","paper_type":"原创研究"}' FROM papers;
		INSERT INTO topics(id,slug,name,facet_schema,backfill_from) SELECT 2,'other','其他',facet_schema,backfill_from FROM topics WHERE id=1;
		INSERT INTO topic_memberships(topic_id,paper_id,review) VALUES(2,11,'{"title_zh":"另一个译名"}')`)
	f := store.Filters{Include: map[string][]string{"venue": {"ACL"}, "task": {"知识抽取"}}, Exclude: map[string][]string{"venue": {"TKDE"}}}
	r, err := s.Search(t.Context(), store.SearchRequest{Filters: f})
	if err != nil || r.Total != 1 || r.Counts["venue"]["EMNLP"] != 1 || r.Counts["venue"]["TKDE"] != 0 || r.Counts["task"]["本体工程"] != 0 {
		t.Fatal("同组计数应保留跨维条件和排除项", r.Counts, err)
	}
	hit := r.Papers[0]
	if hit.PublicationStatus != "在线发表" || hit.PaperType != "原创研究" || !slices.Equal(hit.FacetTags, []string{"task:知识抽取"}) {
		t.Fatal("列表分类包含待核值或缺少已判分类", hit)
	}
	for term, want := range map[string]int{"内中文": 4, "另一个译名": 0, "_100%": 1, "%": 1} {
		r, err := s.Search(t.Context(), store.SearchRequest{Filters: store.Filters{Q: term}})
		if err != nil || r.Total != want {
			t.Errorf("关键词 %q 得到 %d 篇，期望 %d，错误 %v", term, r.Total, want, err)
		}
	}
	execSQL(t, s.DB, "UPDATE topic_memberships SET inclusion_status='明确非主题' WHERE topic_id=1 AND paper_id IN (11,12)")
	withMarks := store.SearchRequest{Marks: []store.Reading{{Paper: "12", Reading: "已隐藏"}, {Paper: "13", Reading: "已隐藏"}}}
	r, err = s.Search(t.Context(), withMarks)
	if err != nil || r.Total != 1 || r.Counts["status"]["明确非主题"] != 1 || r.Counts["reading"]["已隐藏"] != 1 {
		t.Fatal("默认视图的同组计数应保留另一组的隐藏条件", r.Total, r.Counts, err)
	}
}
