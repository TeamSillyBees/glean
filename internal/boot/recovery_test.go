package boot_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
	"github.com/teamsillybees/glean/internal/worker"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestIncrementalEditionAndHistoricIndexWindows(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	plan := func(source, selector, to string) int {
		t.Helper()
		n, e := s.Plan(ctx, store.PlanOptions{Topic: "llm-agent", Mode: "incremental", Source: source, Selector: selector, To: to})
		if e != nil {
			t.Fatal(e)
		}
		return n
	}
	if plan("openreview", "ICLR.cc/2025/Conference", "2026-01-10") != 1 {
		t.Fatal("跨年后漏掉上届会议")
	}
	j, e := s.Claim(ctx, "")
	if e != nil || j == nil {
		t.Fatal(e)
	}
	if e = s.Complete(ctx, j, collect.Page{}); e != nil {
		t.Fatal(e)
	}
	if plan("openreview", "ICLR.cc/2025/Conference", "2026-01-11") != 0 {
		t.Fatal("次日又全拉已完成会议")
	}
	if plan("openreview", "ICLR.cc/2025/Conference", "2026-02-11") != 1 {
		t.Fatal("旧会议卷没有定期复查")
	}
	if n := plan("openalex", "1041-4347", "2026-02-10"); n != 2 {
		t.Fatalf("期望最近一周和一个历史月，得到 %d", n)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE source='openalex' AND window_to<'2026-02-01'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE source='openalex' AND window_from='2026-02-04'", 1)
}
func TestCommittedMetadataAndUnicodeQuarantine(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	add := func(source, selector string, rs []collect.Record) {
		t.Helper()
		run(t, "plan", "-source", source, "-selector", selector, "-from", "2025-01-01", "-to", "2025-01-02")
		j, e := s.Claim(ctx, "backfill")
		if e != nil || j == nil {
			t.Fatal("领取", e)
		}
		if e = s.Complete(ctx, j, collect.Page{Records: rs}); e != nil {
			t.Fatal("提交", store.DBError(e))
		}
	}
	add("acl", "2025.acl-short", []collect.Record{
		{Key: "A", IDs: []collect.Identifier{{Type: "doi", Value: "10.1234/a"}}, Raw: json.RawMessage(`{"title":"A"}`), Bibliography: collect.Bibliography{Title: "ACL title", Venue: "ACL", Track: "short", Published: "2025-01", Abstract: "Public abstract", License: "CC BY 4.0"}},
		{Key: "invalid", IDs: []collect.Identifier{{Type: "acl", Value: "bad"}}, Raw: json.RawMessage(`{"title":"a\u0000b"}`)},
	})
	add("crossref", "1041-4347", []collect.Record{{Key: "A", IDs: []collect.Identifier{{Type: "doi", Value: "10.1234/a"}}, Raw: json.RawMessage(`{"DOI":"10.1234/a"}`), Bibliography: collect.Bibliography{Title: "Official title", Venue: "Proceedings of ACL", Published: "2025-01-23"}}})
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_rejections", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE published='2025-01-23' AND venue='Proceedings of ACL' AND fields->>'track'='short' AND public_abstract->>'text'='Public abstract'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE merged_into IS NULL", 1)
	var selector string
	if e := s.DB.QueryRow("SELECT selector FROM topic_sources WHERE source='arxiv' AND path_kind='query' AND enabled LIMIT 1").Scan(&selector); e != nil {
		t.Fatal(e)
	}
	add("arxiv", selector, []collect.Record{{Key: "2501.00123", Version: "v1", IDs: []collect.Identifier{{Type: "arxiv", Value: "2501.00123"}}, Relations: []collect.Relation{{Kind: "preprint_of", Target: collect.Identifier{Type: "doi", Value: "10.1234/later"}}}, Raw: json.RawMessage(`{"v":1}`), Bibliography: collect.Bibliography{Title: "Preprint", Venue: "arXiv", PreprintDate: "2025-01-01"}}})
	countSQL(t, s.DB, "SELECT count(*) FROM related_papers", 0)
	add("openalex", "1041-4347", []collect.Record{{Key: "W51", IDs: []collect.Identifier{{Type: "doi", Value: "10.1234/later"}}, Raw: json.RawMessage(`{"id":"W51"}`), Bibliography: collect.Bibliography{Title: "Formal"}}})
	countSQL(t, s.DB, "SELECT count(*) FROM related_papers", 2)
	found, e := s.Search(ctx, store.SearchRequest{Filters: store.Filters{Sort: "changes"}})
	if e != nil || found.Total != 2 {
		t.Fatal("正式版晚于预印本入库，变化视图缺失", found.Total, e)
	}
}

type onceDisconnected struct {
	driver.Connector
	broke atomic.Bool
}

func (c *onceDisconnected) Connect(ctx context.Context) (driver.Conn, error) {
	if c.broke.CompareAndSwap(false, true) {
		return nil, &pq.Error{Code: "08006"}
	}
	return c.Connector.Connect(ctx)
}

type emptySource struct{}

func (emptySource) Fetch(context.Context, collect.Scope, string) (collect.Page, error) {
	return collect.Page{}, nil
}
func TestResidentWorkerSurvivesTransientClaim(t *testing.T) {
	s := testStore(t)
	run(t, "plan", "-source", "acl", "-selector", "2025.acl-short", "-to", "2025-12-31")
	underlying, e := pq.NewConnector(os.Getenv("GLEAN_DATABASE_URL"))
	if e != nil {
		t.Fatal("无法连接测试库")
	}
	flaky := &onceDisconnected{Connector: underlying}
	db := sql.OpenDB(flaky)
	defer db.Close()
	w := worker.Worker{Store: &store.Store{DB: db, IDs: s.IDs}, Sources: map[string]collect.Source{"acl": emptySource{}}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx, "backfill", 1) }()
	for {
		var n int
		if e = s.DB.QueryRow("SELECT count(*) FROM jobs WHERE status='done'").Scan(&n); e != nil {
			t.Fatal(e)
		}
		if n == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatal("常驻进程提前退出", err)
		case <-ctx.Done():
			t.Fatal("连接恢复后未完成采集")
		case <-time.After(40 * time.Millisecond):
		}
	}
	cancel()
	if e = <-done; e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestUnpublishedVolumeRemainsRunnable(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	run(t, "plan", "-source", "acl", "-selector", "2026.emnlp-main", "-to", "2026-12-31")
	execSQL(t, s.DB, "UPDATE jobs SET attempts=8")
	w := worker.Worker{Store: s, Sources: map[string]collect.Source{"acl": pendingVolume{}}}
	if ok, e := w.Step(ctx, "backfill"); !ok || e != nil {
		t.Fatal(e)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE status='queued' AND run_after>now()+interval '23 hours'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM source_slots WHERE source='acl' AND available_at<now()+interval '1 minute'", 1)
	all, err := s.Checkpoints(ctx, store.DefaultTopic, 0, 10, false)
	if err != nil || len(all) != 1 || !all[0].AwaitingPublication {
		t.Fatal("任务明细应显示待发布复查", all, err)
	}
	gaps, err := s.Checkpoints(ctx, store.DefaultTopic, 0, 10, true)
	if err != nil || len(gaps) != 0 {
		t.Fatal("待发布卷被列为中断", gaps, err)
	}
	groups, err := s.Coverage(ctx, store.DefaultTopic)
	if err != nil {
		t.Fatal(err)
	}
	var pending, interrupted int
	for _, group := range groups {
		pending += group.AwaitingPublication
		interrupted += group.Interrupted
	}
	if pending != 1 || interrupted != 0 {
		t.Fatalf("来源覆盖应有一卷待发布，得到待发布 %d、中断 %d", pending, interrupted)
	}
	var id int64
	if e := s.DB.QueryRow("SELECT id FROM jobs").Scan(&id); e != nil {
		t.Fatal(e)
	}
	run(t, "pause", strconv.FormatInt(id, 10))
	run(t, "resume", strconv.FormatInt(id, 10))
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='acl'")
	w.Sources["acl"] = emptySource{}
	if _, e := w.Step(ctx, ""); e != nil {
		t.Fatal(e)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE status='done'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE awaiting_publication", 0)
}

type pendingVolume struct{}

func (pendingVolume) Fetch(context.Context, collect.Scope, string) (collect.Page, error) {
	return collect.Page{}, &collect.SourceError{Pending: true, Retry: true, After: 24 * time.Hour, Message: "指定卷尚未发布"}
}
