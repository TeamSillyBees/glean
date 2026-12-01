package boot_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/snowflake"
	"github.com/lib/pq"
	"github.com/teamsillybees/glean/internal/boot"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
	"github.com/teamsillybees/glean/internal/worker"
)

// Each test uses only its new schema, including when several tests use the same database.
func testStore(t *testing.T, beforeMigration ...func(*sql.DB)) *store.Store {
	t.Helper()
	dsn := os.Getenv("GLEAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要 GLEAN_TEST_DATABASE_URL 指向 PostgreSQL 16 测试库")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(store.DBError(err))
	}
	t.Cleanup(func() { admin.Close() })
	schema := "glean_test_" + strings.ToLower(rand.Text())
	if _, err = admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(store.DBError(err))
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE"); err != nil {
			t.Error(store.DBError(err))
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("测试库需要 PostgreSQL URL")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	t.Setenv("GLEAN_DATABASE_URL", u.String())
	t.Setenv("GLEAN_NODE_ID", "24")
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(store.DBError(err))
	}
	t.Cleanup(func() { db.Close() })
	for _, setup := range beforeMigration {
		setup(db)
	}
	run(t, "migrate")
	run(t, "migrate")
	node, err := snowflake.NewNode(25)
	if err != nil {
		t.Fatal(err)
	}
	return &store.Store{DB: db, IDs: node}
}

func run(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := boot.Run(t.Context(), args, &out); err != nil {
		t.Fatal(args[0], err)
	}
	return out.String()
}
func execSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(store.DBError(err))
	}
}
func countSQL(t *testing.T, db *sql.DB, q string, want int) {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(store.DBError(err))
	}
	if n != want {
		t.Fatalf("%s 得到 %d，预期 %d", q, n, want)
	}
}

// Exercise the production adapters with deterministic upstream responses, including a failed page.
type routeTo struct {
	target    *url.URL
	transport http.RoundTripper
}

func (rt routeTo) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.URL.Path = "/" + r.URL.Host + r.URL.Path
	copy.URL.Host, copy.URL.Scheme = rt.target.Host, rt.target.Scheme
	return rt.transport.RoundTrip(copy)
}

func TestInterruptedPageThroughCLIWorkerAndAPI(t *testing.T) {
	s := testStore(t)
	var secondAttempts atomic.Int32
	item := func(n int) map[string]any {
		return map[string]any{"DOI": fmt.Sprintf("10.1234/work-%d", n), "title": []string{fmt.Sprintf("Paper %d", n)}, "published-online": map[string]any{"date-parts": [][]int{{2025, 1, 1}}}}
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.crossref.org/works":
			items := []map[string]any{}
			cursor := r.URL.Query().Get("cursor")
			switch cursor {
			case "*":
				for i := 1; i <= 100; i++ {
					items = append(items, item(i))
				}
			case "page-two":
				if secondAttempts.Add(1) == 1 {
					w.Header().Set("Retry-After", "90")
					w.WriteHeader(429)
					return
				}
				items = append(items, item(1), item(101))
			default:
				t.Error("恢复时请求了错误的页")
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"next-cursor": "page-two", "items": items}})
		case "/api.openalex.org/works":
			fmt.Fprint(w, `{"meta":{"next_cursor":null},"results":[
				{"id":"https://openalex.org/W11","title":"Index title","doi":"https://doi.org/10.1234/WORK-1","abstract_inverted_index":{"searchable":[0]}},
				{"id":"https://openalex.org/W12","title":"Paper 1"}]}`)
		case "/export.arxiv.org/api/query":
			fmt.Fprint(w, `<feed><startIndex>0</startIndex><totalResults>1</totalResults><entry><updated>2025-01-01T00:00:00Z</updated><id>http://arxiv.org/abs/2501.12345v2</id><published>2025-01-01T00:00:00Z</published><title>Preprint</title><doi>10.1234/work-1</doi></entry></feed>`)
		default:
			t.Error("意外的上游路径")
			w.WriteHeader(404)
		}
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	sources := collect.Registry(collect.Config{Client: &http.Client{Transport: routeTo{target, up.Client().Transport}}})
	w := worker.Worker{Store: s, Sources: sources}
	step := func(mode string, want bool) {
		t.Helper()
		got, err := w.Step(t.Context(), mode)
		if err != nil || got != want {
			t.Fatalf("领取 %s 得到 %v，错误 %v", mode, got, err)
		}
	}
	plan := func(source, mode string) string {
		args := []string{"plan", "-mode", mode, "-source", source, "-from", "2025-01-01", "-to", "2025-01-01"}
		if source != "arxiv" {
			args = append(args, "-selector", "1041-4347")
		}
		return run(t, args...)
	}
	if !strings.Contains(plan("crossref", "backfill"), "新增 1 ") || !strings.Contains(plan("crossref", "backfill"), "新增 0 ") {
		t.Fatal("重复安排同一天产生了新任务")
	}
	step("backfill", true)
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
	step("backfill", true)
	var states []store.Checkpoint
	if err := json.Unmarshal([]byte(run(t, "status")), &states); err != nil {
		t.Fatal(err)
	}
	c := states[0]
	if c.Status != "queued" || c.Pages != 1 || c.Records != 100 || !c.HasCursor || !strings.Contains(c.LastError, "429") || c.RunAfter.Before(time.Now().Add(time.Minute)) || c.Venue != "IEEE Transactions on Knowledge and Data Engineering" {
		t.Fatalf("限流后游标或等待时间错误 %+v", c)
	}
	step("backfill", false)
	plan("openalex", "incremental")
	plan("arxiv", "incremental")
	step("incremental", true)
	step("incremental", true)

	api := boot.Handler(s)
	get := func(path string) string {
		t.Helper()
		rr := httptest.NewRecorder()
		api.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
		if rr.Code != 200 {
			t.Fatal(path, rr.Code)
		}
		return rr.Body.String()
	}
	var papers []store.Paper
	if err := json.Unmarshal([]byte(get("/api/papers?limit=200")), &papers); err != nil || len(papers) != 102 {
		t.Fatalf("其他来源在限流期间不可浏览，篇数 %d，错误 %v", len(papers), err)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE title='Paper 1'", 2)
	var formal int64
	if err := s.DB.QueryRow("SELECT paper_id FROM paper_identifiers WHERE id_type='doi' AND id_value='10.1234/work-1'").Scan(&formal); err != nil {
		t.Fatal(err)
	}
	var detail store.Detail
	body := get("/api/papers/" + strconv.FormatInt(formal, 10))
	if err := json.Unmarshal([]byte(body), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Title != "Paper 1" || len(detail.Observations) != 2 || detail.Observations[0].OnlineDate != "2025-01-01" || len(detail.Related) != 1 || detail.Related[0].Kind != "has_preprint" {
		t.Fatalf("跨源详情或正式版链接错误 %+v", detail)
	}
	if strings.Contains(body, "searchable") {
		t.Fatal("公开详情返回了来源摘要")
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE search_tsv @@ to_tsquery('simple','searchable')", 1)
	other, err := s.Detail(t.Context(), store.DefaultTopic, detail.Related[0].ID)
	if err != nil || len(other.Related) != 1 || other.Related[0].ID != formal || other.Related[0].Kind != "preprint_of" || other.Observations[0].Version != "v2" {
		t.Fatalf("预印本反向链接错误 %+v %v", other, err)
	}

	id := strconv.FormatInt(c.ID, 10)
	var coverage []store.Coverage
	if err := json.Unmarshal([]byte(get("/api/coverage")), &coverage); err != nil {
		t.Fatal(err)
	}
	interrupted := 0
	for _, group := range coverage {
		interrupted += group.Interrupted
	}
	if interrupted != 1 {
		t.Fatalf("应显示一个中断待补任务，得到 %d", interrupted)
	}
	if err := json.Unmarshal([]byte(get("/api/checkpoints?interrupted=true")), &states); err != nil || len(states) != 1 || states[0].ID != c.ID {
		t.Fatal("中断任务入口未返回退避中的分页", err)
	}
	run(t, "resume", id)
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE id="+id+" AND attempts=0 AND last_error='' AND run_after<=clock_timestamp()", 1)
	step("backfill", false) // Manual resume still respects the upstream's Retry-After.
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
	restarted := worker.Worker{Store: s, Sources: sources}
	ok, err := restarted.Step(t.Context(), "backfill")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if secondAttempts.Load() != 2 {
		t.Fatal("新 worker 没有原页重试")
	}
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE status='done'", 3)
	countSQL(t, s.DB, "SELECT count(*) FROM papers", 103)
	countSQL(t, s.DB, "SELECT count(*) FROM source_observations WHERE source='crossref'", 101)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE source='crossref' AND pages=2 AND records=102", 1)
}

func TestClaimExpiryAtomicPageAndIdentityBridge(t *testing.T) {
	s := testStore(t)
	run(t, "plan", "-source", "crossref", "-selector", "1041-4347", "-from", "2025-01-31", "-to", "2025-02-01")
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE window_from=window_to", 2)
	// A locked first job must not prevent another process from claiming the next available job.
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var held int64
	if err = tx.QueryRow("SELECT id FROM jobs ORDER BY id LIMIT 1 FOR UPDATE").Scan(&held); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	old, err := s.Claim(ctx, "backfill")
	if err != nil || old == nil || old.ID == held {
		t.Fatal("未跳过已锁任务", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Claim(ctx, ""); err != nil || next != nil {
		t.Fatal("同一来源被并发领取", err)
	}
	run(t, "pause", strconv.FormatInt(held, 10))
	record := func(key string, ids ...collect.Identifier) collect.Record {
		raw, _ := json.Marshal(map[string]string{"key": key})
		return collect.Record{Key: key, IDs: ids, Raw: raw, Bibliography: collect.Bibliography{Title: "Same title"}}
	}
	d := collect.Identifier{Type: "doi", Value: "10.1234/identity"}
	a := collect.Identifier{Type: "openalex", Value: "W55"}
	first := record("one", d)
	bad := record("bad", a)
	bad.Raw = json.RawMessage(`{`)
	if err = s.Complete(t.Context(), old, collect.Page{Records: []collect.Record{first, bad}, Next: "second"}); err == nil {
		t.Fatal("无效原始 JSON 被当成成功页")
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers", 0)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE pages>0 OR cursor_value<>''", 0)
	// Simulate loss of the process that owned the lease.
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
	execSQL(t, s.DB, "UPDATE jobs SET lease_until=now() WHERE id=$1", old.ID)
	var claims [2]*store.Job
	var errs [2]error
	var group sync.WaitGroup
	for i := range claims {
		group.Go(func() { claims[i], errs[i] = s.Claim(t.Context(), "") })
	}
	group.Wait()
	var current *store.Job
	for i, j := range claims {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if j != nil {
			if current != nil {
				t.Fatal("同一页被领取两次")
			}
			current = j
		}
	}
	if current == nil || current.ID != old.ID || current.ClaimID == old.ClaimID {
		t.Fatal("未收回过期任务")
	}
	if err = s.Complete(t.Context(), old, collect.Page{}); !errors.Is(err, store.ErrLostClaim) {
		t.Fatal("过期领取可以覆盖新进度", err)
	}
	if err = s.Complete(t.Context(), current, collect.Page{Records: []collect.Record{first, record("two", a)}, Next: "bridge-page"}); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, `UPDATE topic_memberships SET inclusion_status='正式纳入',facet_tags=ARRAY['task:知识抽取']
		WHERE paper_id=(SELECT paper_id FROM paper_identifiers WHERE id_type='openalex' AND id_value='W55')`)
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
	current, err = s.Claim(t.Context(), "backfill")
	if err != nil || current == nil || current.Cursor != "bridge-page" {
		t.Fatal("无法继续归并页", err)
	}
	p := collect.Page{Records: []collect.Record{record("bridge", d, a), record("conflict", a, collect.Identifier{Type: "doi", Value: "10.1234/different"})}}
	if err = s.Complete(t.Context(), current, p); err != nil {
		t.Fatal(err)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers WHERE merged_into IS NULL", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships WHERE inclusion_status='正式纳入' AND facet_tags && ARRAY['task:知识抽取']", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM source_observations WHERE paper_id IS NOT NULL", 3)
	countSQL(t, s.DB, "SELECT count(*) FROM source_observations WHERE paper_id IS NULL AND identity_issue<>''", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_hits", 4)
}

func TestBothModesContinueTheirOpenCursors(t *testing.T) {
	s := testStore(t)
	for _, mode := range []string{"backfill", "incremental"} {
		run(t, "plan", "-source", "crossref", "-selector", "1041-4347", "-from", "2025-01-31", "-to", "2025-02-01", "-mode", mode)
	}
	// Two historical month slices and one recent window share the same upstream slot.
	for i, mode := range []string{"incremental", "backfill", "incremental", "backfill"} {
		execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
		j, err := s.Claim(t.Context(), "")
		if err != nil || j == nil || j.Scope.Mode != mode {
			t.Fatalf("领取 %s，得到 %+v %v", mode, j, err)
		}
		var p collect.Page
		if i < 2 {
			key := "10.1234/" + mode
			p = collect.Page{Next: "second", Records: []collect.Record{{Key: key, IDs: []collect.Identifier{{Type: "doi", Value: key}}, Raw: json.RawMessage(`{}`)}}}
		} else if j.Cursor != "second" {
			t.Fatal("切换模式后遗留了上一页的有效游标")
		}
		if err = s.Complete(t.Context(), j, p); err != nil {
			t.Fatal(err)
		}
	}
}
