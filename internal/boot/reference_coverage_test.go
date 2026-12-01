package boot_test

import (
	"encoding/json"
	"testing"

	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
)

func TestReferenceCoverageByTopicAndYear(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	execSQL(t, s.DB, `INSERT INTO topics(id,slug,name,backfill_from) VALUES(2,'other','其他主题','2025-01-01');
		INSERT INTO topic_sources(topic_id,source,path_kind,selector,venue_id,edition_year,update_clock)
		SELECT 2,source,path_kind,selector,venue_id,edition_year,update_clock FROM topic_sources WHERE topic_id=1 AND enabled AND
			(selector IN ('db/conf/cikm/cikm2025.bht','ICLR.cc/2025/Conference','1041-4347','large language model knowledge graph'))`)
	refs, err := s.LoadReferences(ctx, "other", "书目", "测试", []store.Reference{
		{Key: "dblp", Title: "未收会议论文", Venue: "Conference on Information and Knowledge Management", Year: 2025},
		{Key: "openreview", Title: "会议报告", Venue: "ICLR 2025 Poster", Year: 2025},
		{Key: "journal", Title: "期刊论文", Venue: "TKDE", Year: 2025},
		{Key: "issn", Title: "另一篇论文", IDs: map[string]string{"issn": "1041-4347"}, Year: 2025},
		{Key: "issn2", Title: "第三篇论文", IDs: map[string]string{"issn": "1041-4347"}, Year: 2025},
		{Key: "query", Title: "预印本", Venue: "arXiv", Year: 2025},
		{Key: "later", Title: "次年预印本", Venue: "arXiv", Year: 2026},
		{Key: "arxiv-id", Title: "仅有预印本标识", IDs: map[string]string{"arxiv": "2501.12345"}, Year: 2025},
		{Key: "arxiv-doi", Title: "仅有预印本 DOI", IDs: map[string]string{"doi": "10.48550/arXiv.2502.12345"}, Year: 2025},
		{Key: "bio", Title: "生物预印本", Venue: "bioRxiv", Year: 2025},
		{Key: "med", Title: "临床预印本", Link: "https://www.medrxiv.org/content/10.1101/123v1", Year: 2025},
		{Key: "epmc-med", Title: "旧索引题名", Link: "https://europepmc.org/article/MED/42", Year: 2025},
		{Key: "epmc-pmc", Title: "另一条旧索引题名", Link: "https://europepmc.org/article/PMC/PMC807", Year: 2025},
	})
	if err != nil || refs.Items != 13 {
		t.Fatal("独立书目导入", refs.Items, err)
	}
	add := func(id int, source, selector, from, to, status, last string) {
		t.Helper()
		execSQL(t, s.DB, `INSERT INTO crawl_checkpoints(id,topic_id,source,path_kind,selector,venue_id,mode,topic_since,window_from,window_to)
			SELECT $1,topic_id,source,path_kind,selector,venue_id,'backfill','2025-01-01',$4,$5 FROM topic_sources
			WHERE topic_id=2 AND source=$2 AND selector=$3`, id, source, selector, from, to)
		execSQL(t, s.DB, `INSERT INTO jobs(id,checkpoint_id,status,last_error) VALUES($1,$1,$2,$3)`, id, status, last)
	}
	add(10, "dblp", "db/conf/cikm/cikm2025.bht", "2025-01-01", "2025-12-31", "done", "")
	add(11, "openreview", "ICLR.cc/2025/Conference", "2025-01-01", "2025-12-31", "paused", "")
	add(12, "crossref", "1041-4347", "2025-01-01", "2025-01-31", "done", "")
	add(13, "crossref", "large language model knowledge graph", "2025-01-01", "2025-03-01", "queued", "来源返回 HTTP 429")
	reasons := func() map[string]string {
		t.Helper()
		r, err := s.Compare(ctx, refs.ID, store.Comparison{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, item := range r.Items {
			out[item.Key] = item.Reason
		}
		return out
	}
	const absent = "来源未收录（已查指定卷/期）"
	r := reasons()
	if r["dblp"] != absent || r["openreview"] != "采集中断待补" || r["query"] != "采集中断待补" || r["later"] != "载体清单未覆盖" || r["journal"] != "待查" {
		t.Fatal("卷、局部期刊窗口或宽口中断归因错误", r)
	}
	add(14, "crossref", "1041-4347", "2025-02-01", "2025-12-31", "done", "")
	r = reasons()
	if r["journal"] != absent || r["issn"] != absent {
		t.Fatal("整年期刊采集完成后仍未匹配简称或 ISSN", r)
	}
	add(15, "openalex", "1041-4347", "2025-01-01", "2025-12-31", "queued", "")
	if r := reasons(); r["journal"] != "待查" {
		t.Fatal("另一项期刊走查尚未完成", r)
	}
	execSQL(t, s.DB, `UPDATE jobs SET status='done' WHERE id=15;
		INSERT INTO crawl_rejections(checkpoint_id,cursor_value,reason,raw) VALUES(15,'','未读记录','x')`)
	if r := reasons(); r["issn"] != "待查" {
		t.Fatal("仍有未解析的来源记录", r)
	}
	execSQL(t, s.DB, `UPDATE jobs SET status='done',last_error='' WHERE id=13;
		UPDATE jobs SET status='queued',awaiting_publication=true,last_error='卷目录尚未公开' WHERE id=11`)
	r = reasons()
	if r["openreview"] != "待查" || r["query"] != "载体清单未覆盖" || r["arxiv-id"] != "载体清单未覆盖" {
		t.Fatal("待发布的卷与未启用的预印本来源归因错误", r)
	}
	execSQL(t, s.DB, `INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock)
		SELECT 2,source,path_kind,selector,update_clock FROM topic_sources WHERE topic_id=1 AND source='arxiv' AND path_kind='query' AND enabled`)
	r = reasons()
	if r["query"] != "待查" || r["arxiv-id"] != "待查" || r["arxiv-doi"] != "待查" || r["bio"] != "载体清单未覆盖" {
		t.Fatal("按本主题已启用的预印本来源区分查漏原因", r)
	}
	execSQL(t, s.DB, `INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock)
		VALUES(2,'biorxiv','feed','*','published'),(2,'medrxiv','feed','*','published')`)
	if r := reasons(); r["bio"] != "待查" || r["med"] != "待查" {
		t.Fatal("启用的生物医学预印本目录未纳入查漏", r)
	}
	add(16, "medrxiv", "*", "2025-04-01", "2025-04-01", "failed", "来源中断")
	if r := reasons(); r["med"] != "采集中断待补" || r["bio"] != "待查" {
		t.Fatal("预印本日期目录中断未显示", r)
	}
	execSQL(t, s.DB, "UPDATE jobs SET run_after=now()+interval '1 day' WHERE status='queued'")
	if err = s.Change(ctx, "other", 16, "resume", false); err != nil {
		t.Fatal(err)
	}
	job, err := s.Claim(ctx, "backfill")
	if err != nil || job == nil || job.ID != 16 {
		t.Fatal("未取得 medRxiv 任务", err)
	}
	rec := collect.Record{Key: "10.1101/123", URL: "https://doi.org/10.1101/123", IDs: []collect.Identifier{{Type: "doi", Value: "10.1101/123"}},
		Version: "v2", Bibliography: collect.Bibliography{Title: "Revised title", PreprintDate: "2025-04-01"}, Raw: json.RawMessage(`{}`)}
	if err = s.Complete(ctx, job, collect.Page{Records: []collect.Record{rec}}); err != nil {
		t.Fatal(err)
	}
	if r := reasons(); r["med"] != "已找到" {
		t.Fatal("旧版本链接未匹配到按 DOI 收录的预印本", r["med"])
	}
	execSQL(t, s.DB, "INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock) VALUES(2,'pubmed','query','imaging','updated')")
	run(t, "plan", "-topic", "other", "-source", "pubmed", "-from", "2025-04-01", "-to", "2025-04-01")
	job, err = s.Claim(ctx, "backfill")
	if err != nil || job == nil || job.Scope.Source != "pubmed" {
		t.Fatal("未取得 PubMed 任务", err)
	}
	if err = s.Complete(ctx, job, collect.Page{Records: []collect.Record{
		{Key: "42", URL: "https://pubmed.ncbi.nlm.nih.gov/42/", IDs: []collect.Identifier{{Type: "pmid", Value: "42"}}, Raw: json.RawMessage(`{}`)},
		{Key: "83", URL: "https://pubmed.ncbi.nlm.nih.gov/83/", IDs: []collect.Identifier{{Type: "pmid", Value: "83"}, {Type: "pmcid", Value: "PMC807"}}, Raw: json.RawMessage(`{}`)},
	}}); err != nil {
		t.Fatal(err)
	}
	if r := reasons(); r["epmc-med"] != "已找到" || r["epmc-pmc"] != "已找到" {
		t.Fatal("Europe PMC 历史链接未匹配到 PubMed 收录的记录", r)
	}
}
