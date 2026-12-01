package boot_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/teamsillybees/glean/internal/boot"
	"github.com/teamsillybees/glean/internal/catalog"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/screen"
	"github.com/teamsillybees/glean/internal/store"
	"github.com/teamsillybees/glean/internal/worker"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestScreenBrowseAndCompare(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	run(t, "plan", "-source", "acl", "-selector", "2025.acl-short", "-to", "2025-12-31")
	job, err := s.Claim(ctx, "")
	if err != nil || job == nil {
		t.Fatal(err)
	}
	var records []collect.Record
	for _, key := range []string{"outside", "relevant", "boundary", "text"} {
		records = append(records, collect.Record{Key: key, URL: "https://aclanthology.org/" + key, IDs: []collect.Identifier{{Type: "doi", Value: "10.1234/" + key}}, Raw: json.RawMessage(strconv.Quote(key)), Bibliography: collect.Bibliography{Title: key, Venue: "ACL", Track: "short", Abstract: "available abstract", License: "CC BY 4.0", Published: "2025-05-20"}})
	}
	if err = s.Complete(ctx, job, collect.Page{Records: records}); err != nil {
		t.Fatal(err)
	}
	// The classifier may accept a paper with a bibliographic date disagreement.
	execSQL(t, s.DB, `UPDATE papers SET has_field_conflict=true,conflict_fields=ARRAY['online_date'] WHERE title='relevant'`)
	var raw []byte
	var schema catalog.Schema
	if err = s.DB.QueryRow("SELECT facet_schema FROM topics WHERE slug=$1", store.DefaultTopic).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	var jevCalls, terraCalls, textCalls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("缺少模型请求")
			return
		}
		if r.URL.Path == "/jev" {
			jevCalls++
			var req struct {
				State     struct{ Bibliography collect.Bibliography }
				Questions map[string]any
			}
			json.Unmarshal(body, &req)
			if len(req.Questions) != 2 {
				t.Error("缺失信息充分度问题")
			}
			choice := "related"
			if req.State.Bibliography.Title == "outside" {
				choice = "outside"
			}
			probs := map[string]float64{"related": 0, "adjacent": 0, "outside": 0}
			probs[choice] = 1
			json.NewEncoder(w).Encode(map[string]any{"model": "fixture-jev", "answers": map[string]any{"relevance": map[string]any{"type": "choice", "choice": choice, "confidence": 1, "probabilities": probs}, "insufficient": map[string]any{"type": "noul", "noul": 0}}})
			return
		}
		terraCalls++
		var req struct{ Messages []struct{ Content string } }
		json.Unmarshal(body, &req)
		var state struct {
			Bibliography collect.Bibliography
			Fulltext     string
		}
		json.Unmarshal([]byte(req.Messages[1].Content), &state)
		if state.Bibliography.Title == "outside" {
			t.Error("高置信度排除仍消耗精判请求")
		}
		v := schema.Pending("正式纳入")
		v.TitleZH = "测试中文题名"
		v.Summary = "测试方法要点"
		v.Type = "原创研究"
		v.Facets["dir"] = []string{"LLM → 知识构建与治理"}
		v.Facets["task"] = []string{"知识抽取"}
		if state.Bibliography.Title != "relevant" && state.Fulltext == "" {
			v.NeedsText = true
			v.Card = &catalog.Card{For: "题名涉及知识抽取", Against: "摘要缺少方法描述", Reason: "缺正文方法段", Check: "方法部分"}
		}
		b, _ := json.Marshal(v)
		json.NewEncoder(w).Encode(map[string]any{"model": "fixture-terra", "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(b)}}}})
	}))
	defer up.Close()
	config := screen.Config{Client: up.Client(), Jev: screen.Provider{URL: up.URL + "/jev", Key: "fixture", Model: "J", RPM: 10000, Calls: 100, Tokens: 1000000}, Terra: screen.Provider{URL: up.URL + "/terra", Key: "fixture", Model: "T", RPM: 10000, Calls: 100, Tokens: 1000000}, BackfillPercent: 80, Text: func(_ context.Context, a screen.Work) (string, error) {
		textCalls++
		if a.Fields.Title == "text" {
			return "Methods of the paper", nil
		}
		return "", screen.ErrNoText
	}}
	sw := screen.Worker{Store: s, Config: config}
	for i := 0; i < 30; i++ {
		execSQL(t, s.DB, "UPDATE model_rate SET next_call=now()")
		worked, e := sw.Step(ctx, "")
		if e != nil {
			t.Fatal(e)
		}
		if !worked {
			break
		}
	}
	if jevCalls != 4 || terraCalls != 4 || textCalls != 2 {
		t.Fatalf("模型或补取调用数不符 %d %d %d", jevCalls, terraCalls, textCalls)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships m JOIN adjudication_cards c USING(topic_id,paper_id) WHERE NOT c.resolved AND m.inclusion_status='待核实' AND c.recommendation->>'status'='正式纳入'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM adjudication_cards WHERE NOT resolved", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships WHERE review->>'depth'='已核正文'", 1)
	filter := store.Filters{Include: map[string][]string{"venue": {"ACL", "EMNLP"}, "dir": {"LLM → 知识构建与治理"}, "task": {"本体工程", "知识抽取"}}}
	v, err := s.Search(ctx, store.SearchRequest{Filters: filter, Limit: 2})
	if err != nil || v.Total != 3 || len(v.Papers) != 2 || v.Next == "" || v.Counts["venue"]["ACL"] != 3 {
		t.Fatal("组合筛选", v, err)
	}
	second, err := s.Search(ctx, store.SearchRequest{Filters: filter, Limit: 2, Cursor: v.Next})
	if err != nil || len(second.Papers) != 1 || second.Papers[0].ID == v.Papers[1].ID {
		t.Fatal("稳定翻页", err)
	}
	var id int64
	if err = s.DB.QueryRow("SELECT paper_id FROM adjudication_cards").Scan(&id); err != nil {
		t.Fatal(err)
	}
	api := boot.Handler(s)
	request := func(method, path string, body any, cookie *http.Cookie, want int) []byte {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s HTTP %d，预期 %d", method, path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	login := func(name, role string) *http.Cookie {
		t.Helper()
		pw := rand.Text()
		if e := s.CreateUser(ctx, name, role, pw); e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(map[string]string{"name": name, "password": pw})
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", bytes.NewReader(b)))
		cookies := w.Result().Cookies()
		if w.Code != 200 || len(cookies) != 1 || !cookies[0].HttpOnly {
			t.Fatal("无法建立 Cookie 会话")
		}
		return cookies[0]
	}
	reader, admin := login("reader", "reader"), login("admin", "maintainer")
	newTopic := map[string]any{"slug": "imaging-lab", "name": "影像研究", "schema": schema, "from": "2025-01-01", "threshold": 0.95}
	request("POST", "/api/topics", newTopic, reader, 403)
	request("POST", "/api/topics", newTopic, admin, 200)
	request("POST", "/api/topics", newTopic, admin, 409)
	newTopic["slug"] = "invalid/name"
	request("POST", "/api/topics", newTopic, admin, 400)
	newTopic["slug"], newTopic["schema"] = "another", catalog.Schema{}
	request("POST", "/api/topics", newTopic, admin, 400)
	countSQL(t, s.DB, "SELECT count(*) FROM topics WHERE slug='imaging-lab'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM topics WHERE slug IN ('invalid/name','another')", 0)
	path := fmt.Sprintf("/api/papers/%d/decision", id)
	request("POST", path, store.Decision{Adopt: true}, nil, 401)
	request("POST", path, store.Decision{Adopt: true}, reader, 403)
	request("POST", path, store.Decision{Adopt: true}, admin, 200)
	request("POST", fmt.Sprintf("/api/papers/%d/rescreen", id), map[string]string{}, admin, 409)
	request("POST", fmt.Sprintf("/api/papers/%d/correction", id), map[string]any{"field": "title", "value": "人工修正", "reason": "与会议目录核对"}, admin, 200)
	execSQL(t, s.DB, "SELECT glean_refresh_paper($1)", id)
	d, e := s.Detail(ctx, store.DefaultTopic, id)
	if e != nil || d.Title != "人工修正" || d.Observations[0].Title != "boundary" || d.Assessment["manual"] != true {
		t.Fatal("人工修改或来源原值丢失", e)
	}
	data := store.Personal{Papers: []store.Reading{{Paper: strconv.FormatInt(id, 10), Reading: "已读", Tags: []string{"再读"}, Updated: time.Now().UTC()}}, Views: []store.SavedView{{Name: "组合", Filters: filter, Updated: time.Now().UTC()}}}
	invalid := store.Personal{Papers: data.Papers, Views: append(slices.Clone(data.Views), store.SavedView{Topic: "missing-topic", Name: "旧主题", Updated: time.Now().UTC()})}
	if b := request("POST", "/api/personal", invalid, reader, 400); !strings.Contains(string(b), "主题不存在") {
		t.Fatal("未知主题未返回可识别的输入错误")
	}
	countSQL(t, s.DB, "SELECT count(*) FROM user_paper_states", 0)
	countSQL(t, s.DB, "SELECT count(*) FROM user_saved_views", 0)
	request("POST", "/api/personal", data, reader, 200)
	data.Papers[0].Reading = "未读"
	data.Papers[0].Updated = data.Papers[0].Updated.Add(-time.Hour)
	request("POST", "/api/personal", data, reader, 200)
	if b := string(request("GET", "/api/personal", nil, reader, 200)); !strings.Contains(b, "已读") || !strings.Contains(b, "组合") {
		t.Fatal("本机合并覆盖了更新的状态")
	}
	if b := string(request("GET", "/api/personal", nil, admin, 200)); strings.Contains(b, "再读") {
		t.Fatal("个人标签跨账号可见")
	}
	var result store.SearchResult
	selectedTag := store.SearchRequest{Filters: store.Filters{Include: map[string][]string{"tag": {"再读"}}}}
	checkSearch := func(q store.SearchRequest, cookie *http.Cookie, want int) {
		t.Helper()
		if err := json.Unmarshal(request("POST", "/api/search", q, cookie, 200), &result); err != nil || result.Total != want {
			t.Fatalf("个人标签检索得到 %d 篇，期望 %d，错误 %v", result.Total, want, err)
		}
	}
	checkSearch(selectedTag, reader, 1)
	selectedTag.Marks = data.Papers
	checkSearch(selectedTag, admin, 0)
	checkSearch(selectedTag, nil, 1)
	request("POST", "/api/search", store.SearchRequest{Marks: make([]store.Reading, 5001)}, nil, 400)

	// The second topic shares papers but has its own schema, assessments and queue.
	execSQL(t, s.DB, `INSERT INTO topics(id,slug,name,backfill_from,facet_schema)
		SELECT 2,'other','另一个主题',backfill_from,facet_schema FROM topics WHERE id=1;
		INSERT INTO topic_memberships(topic_id,paper_id,inclusion_status,manual)
		SELECT 2,paper_id,inclusion_status,manual FROM topic_memberships WHERE topic_id=1;
		UPDATE screening_jobs SET stage='done',status='done' WHERE topic_id=2;
		UPDATE screening_jobs SET stage='L2',status='queued' WHERE topic_id=2 AND paper_id=(SELECT id FROM papers WHERE title='text')`)
	schema.Version = "review-2"
	configBody := map[string]any{"schema": schema, "threshold": 0.98, "from": "2025-01-01"}
	request("POST", "/api/topic?topic=other", configBody, admin, 200)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE topic_id=2 AND stage='L3' AND status='queued'", 1)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE topic_id=1 AND stage='done'", 4)
	execSQL(t, s.DB, "UPDATE screening_jobs SET stage='done',status='done' WHERE topic_id=2 AND stage='L3'")
	request("POST", "/api/topic?topic=other", configBody, admin, 200)
	countSQL(t, s.DB, "SELECT count(*) FROM screening_jobs WHERE topic_id=2 AND stage='L3'", 0)
	request("POST", "/api/sources?topic=other", map[string]any{"source": "crossref", "kind": "issn", "selector": "1041-4347", "venue": "TKDE", "basis": "updated", "enabled": true}, admin, 200)
	if body := string(request("GET", "/api/sources?topic=other", nil, nil, 200)); !strings.Contains(body, "IEEE Transactions on Knowledge and Data Engineering") || strings.Contains(body, "2025.acl-short") {
		t.Fatal("另一主题的来源清单错误")
	}
	var otherSet store.RefSet
	otherRef := map[string]any{"name": "仅本主题", "items": []store.Reference{{Title: "relevant", IDs: map[string]string{"doi": "10.1234/relevant"}, Year: 2025}}}
	if err := json.Unmarshal(request("POST", "/api/references?topic=other", otherRef, admin, 200), &otherSet); err != nil {
		t.Fatal(err)
	}
	if body := string(request("GET", "/api/references", nil, admin, 200)); strings.Contains(body, "仅本主题") {
		t.Fatal("主题参照集串用")
	}
	otherReport, err := s.Compare(ctx, otherSet.ID, store.Comparison{})
	if err != nil || otherReport.Totals.Found != 0 || otherReport.Totals.Reasons["标识归并差异"] != 0 {
		t.Fatal("把其他主题的走查计入本主题找回", otherReport.Totals, err)
	}
	refs, e := s.LoadReferences(ctx, store.DefaultTopic, "独立参照", "测试", []store.Reference{
		{Key: "1", IDs: map[string]string{"doi": "10.1234/relevant"}, Year: 2025, Expected: map[string][]string{
			"topic_status": {"已核相关或参考"}, "eligibility": {"符合"}, "task": {"知识抽取"},
			"dir": {"作用方向待核"}, "llm_role": {"核心算法"}, "medical": {"待核"},
		}},
		{Key: "duplicate", IDs: map[string]string{"doi": "10.1234/RELEVANT"}, Year: 2025},
		{Key: "2", Title: "仅历史库", Venue: "新会议", Year: 2025}, {Key: "3", Title: "回溯起点前", Year: 2024},
		{Key: "outside", IDs: map[string]string{"doi": "10.1234/outside"}, Year: 2025, Expected: map[string][]string{
			"topic_status": {"范围外／方法对照"}, "dir": {"非知识工程／其他应用"}, "task": {"非知识工程任务"}, "llm_role": {"无实质使用"}, "medical": {"否"},
		}},
		{Key: "text", IDs: map[string]string{"doi": "10.1234/text"}, Year: 2025, Expected: map[string][]string{
			"topic_status": {"已核相关或参考"}, "publication_eligibility": {"符合"}, "dir": {"LLM → 知识构建与治理"}, "task": {"本体工程"},
		}},
	})
	if e != nil || refs.Items != 5 {
		t.Fatal("参照去重", refs, e)
	}
	comp := store.Comparison{Search: store.SearchRequest{Filters: store.Filters{Q: "no such title"}}, Save: true}
	report, e := s.Compare(ctx, refs.ID, comp)
	wantAgreement := map[string]store.Agreement{
		"status": {Equal: 3, Compared: 3}, "dir": {Equal: 1, Compared: 1}, "task": {Equal: 1, Compared: 2},
	}
	if e != nil || report.Totals.Found != 3 || report.Totals.Eligible != 4 || !maps.Equal(report.Totals.Agreement, wantAgreement) || report.Totals.Reasons["已找到但被当前筛选隐藏"] != 3 {
		t.Fatal("参照查漏与分类对照", report, e)
	}
	var differing store.Report
	if err := json.Unmarshal(request("POST", fmt.Sprintf("/api/references/%d/report", refs.ID), store.Comparison{Reason: "分类分歧"}, admin, 200), &differing); err != nil {
		t.Fatal(err)
	}
	if differing.Matching != 1 || len(differing.Items) != 1 || differing.Items[0].Key != "text" || !slices.Equal(differing.Items[0].Differences, []string{"task"}) {
		t.Fatal("逐篇分歧应只列出技术任务不同的论文", differing.Items)
	}
	_, e = s.PlanHistory(ctx, store.DefaultTopic, refs.ID)
	if e != nil {
		t.Fatal(e)
	}
	cw := worker.Worker{Store: s}
	if worked, e := cw.Step(ctx, "backfill"); e != nil || !worked {
		t.Fatal("历史导入", e)
	}
	report, e = s.Compare(ctx, refs.ID, comp)
	if e != nil || report.Totals.Found != 3 || report.Previous == nil {
		t.Fatal("历史导入计入了独立采集", report, e)
	}
}
