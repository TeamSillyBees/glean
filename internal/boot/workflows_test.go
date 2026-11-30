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
	"net/http"
	"net/http/httptest"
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
	var raw []byte
	var schema catalog.Schema
	if err = s.DB.QueryRow("SELECT facet_schema FROM topics LIMIT 1").Scan(&raw); err != nil {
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
	path := fmt.Sprintf("/api/papers/%d/decision", id)
	request("POST", path, store.Decision{Adopt: true}, nil, 401)
	request("POST", path, store.Decision{Adopt: true}, reader, 403)
	request("POST", path, store.Decision{Adopt: true}, admin, 200)
	request("POST", fmt.Sprintf("/api/papers/%d/rescreen", id), map[string]string{}, admin, 409)
	request("POST", fmt.Sprintf("/api/papers/%d/correction", id), map[string]any{"field": "title", "value": "人工修正", "reason": "与会议目录核对"}, admin, 200)
	execSQL(t, s.DB, "SELECT glean_refresh_paper($1)", id)
	d, e := s.Detail(ctx, id)
	if e != nil || d.Title != "人工修正" || d.Observations[0].Title != "boundary" || d.Assessment["manual"] != true {
		t.Fatal("人工修改或来源原值丢失", e)
	}
	data := store.Personal{Papers: []store.Reading{{Paper: strconv.FormatInt(id, 10), Reading: "已读", Tags: []string{"再读"}, Updated: time.Now().UTC()}}, Views: []store.SavedView{{Name: "组合", Filters: filter, Updated: time.Now().UTC()}}}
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
	refs, e := s.LoadReferences(ctx, "独立参照", "测试", []store.Reference{
		{Key: "1", IDs: map[string]string{"doi": "10.1234/relevant"}, Expected: map[string][]string{"status": {"正式纳入"}, "task": {"知识抽取"}}, Year: 2025},
		{Key: "duplicate", IDs: map[string]string{"doi": "10.1234/RELEVANT"}, Year: 2025},
		{Key: "2", Title: "仅历史库", Venue: "新会议", Year: 2025}, {Key: "3", Title: "回溯起点前", Year: 2024},
	})
	if e != nil || refs.Items != 3 {
		t.Fatal("参照去重", refs, e)
	}
	comp := store.Comparison{Search: store.SearchRequest{Filters: store.Filters{Q: "no such title"}}, Save: true}
	report, e := s.Compare(ctx, refs.ID, comp)
	if e != nil || report.Totals.Found != 1 || report.Totals.Eligible != 2 || report.Totals.Agreement["status"].Equal != 1 || report.Totals.Reasons["已找到但被当前筛选隐藏"] != 1 {
		t.Fatal("参照查漏与分类对照", report, e)
	}
	_, e = s.PlanHistory(ctx, refs.ID)
	if e != nil {
		t.Fatal(e)
	}
	cw := worker.Worker{Store: s}
	if worked, e := cw.Step(ctx, "backfill"); e != nil || !worked {
		t.Fatal("历史导入", e)
	}
	report, e = s.Compare(ctx, refs.ID, comp)
	if e != nil || report.Totals.Found != 1 || report.Previous == nil {
		t.Fatal("历史导入计入了独立采集", report, e)
	}
}
