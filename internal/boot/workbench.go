package boot

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/teamsillybees/glean/internal/catalog"
	"github.com/teamsillybees/glean/internal/store"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func requestTopic(r *http.Request, fallback string) string {
	if slug := r.URL.Query().Get("topic"); slug != "" {
		return slug
	}
	if fallback != "" {
		return fallback
	}
	return store.DefaultTopic
}

func searchSession(w http.ResponseWriter, r *http.Request, s *store.Store, b *store.SearchRequest) bool {
	w.Header().Set("Cache-Control", "no-store")
	u, err := s.CurrentUser(r.Context(), token(r))
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	if err != nil {
		respond(w, nil, err)
		return false
	}
	b.UserID = u.ID
	b.Marks = nil
	return true
}

func queryFilters(q url.Values) store.Filters {
	f := store.Filters{Since: q.Get("since"), Q: q.Get("q"), From: q.Get("from"), To: q.Get("to"), Sort: q.Get("sort"), SeenFrom: q.Get("seen_from"), SeenTo: q.Get("seen_to"), Preset: q.Get("preset"), Include: map[string][]string{}, Exclude: map[string][]string{}}
	for k, vs := range q {
		switch {
		case strings.HasPrefix(k, "include."):
			f.Include[strings.TrimPrefix(k, "include.")] = vs
		case strings.HasPrefix(k, "exclude."):
			f.Exclude[strings.TrimPrefix(k, "exclude.")] = vs
		case k == "venue" || k == "source" || k == "status" || k == "dir" || k == "task" || k == "medical" || k == "llm_role":
			f.Include[k] = vs
		}
	}
	return f
}
func hasFilters(q url.Values) bool {
	for k := range q {
		if k != "topic" && k != "before" && k != "limit" {
			return true
		}
	}
	return false
}
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	n, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil || n < 1 {
		http.Error(w, "条目 ID 无效", 400)
		return 0, false
	}
	return n, true
}
func workbench(mux *http.ServeMux, s *store.Store) {
	mux.HandleFunc("GET /api/topics", func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.DB.QueryContext(r.Context(), "SELECT slug,name FROM topics ORDER BY id")
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer rows.Close()
		list := []map[string]string{}
		for rows.Next() {
			var slug, name string
			if err = rows.Scan(&slug, &name); err != nil {
				respond(w, nil, err)
				return
			}
			list = append(list, map[string]string{"slug": slug, "name": name})
		}
		respond(w, list, rows.Err())
	})
	mux.HandleFunc("GET /api/topic", func(w http.ResponseWriter, r *http.Request) {
		var schema json.RawMessage
		var name, from, rule string
		var threshold float64
		err := s.DB.QueryRowContext(r.Context(), "SELECT name,backfill_from::text,facet_schema,jev_threshold,screening_rule FROM topics WHERE slug=$1", requestTopic(r, "")).Scan(&name, &from, &schema, &threshold, &rule)
		respond(w, map[string]any{"name": name, "from": from, "schema": schema, "threshold": threshold, "rule": rule, "statuses": catalog.Statuses, "types": catalog.PaperTypes}, err)
	})
	mux.HandleFunc("POST /api/search", func(w http.ResponseWriter, r *http.Request) {
		var b store.SearchRequest
		if !decode(w, r, &b) || !searchSession(w, r, s, &b) {
			return
		}
		b.Topic = requestTopic(r, b.Topic)
		v, e := s.Search(r.Context(), b)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /api/personal", access(s, "reader", func(w http.ResponseWriter, r *http.Request, u store.User) {
		v, e := s.Personal(r.Context(), u.ID)
		respond(w, v, e)
	}))
	mux.HandleFunc("POST /api/personal", access(s, "reader", func(w http.ResponseWriter, r *http.Request, u store.User) {
		var b store.Personal
		if !decode(w, r, &b) {
			return
		}
		e := s.MergePersonal(r.Context(), u.ID, b)
		respond(w, true, e)
	}))
	mux.HandleFunc("POST /api/papers/{id}/decision", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, u store.User) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var b store.Decision
		if !decode(w, r, &b) {
			return
		}
		respond(w, true, s.Decide(r.Context(), requestTopic(r, ""), id, u.ID, b))
	}))
	mux.HandleFunc("POST /api/papers/{id}/correction", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, u store.User) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var b store.Correction
		if !decode(w, r, &b) {
			return
		}
		respond(w, true, s.Correct(r.Context(), id, u.ID, b))
	}))
	mux.HandleFunc("POST /api/papers/{id}/rescreen", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		res, e := s.DB.ExecContext(r.Context(), `UPDATE screening_jobs j SET stage='L1',status='queued',available_at=now(),last_error='',claim=NULL,text_failures=0 FROM topic_memberships m
        WHERE m.paper_id=$1 AND m.topic_id=(SELECT id FROM topics WHERE slug=$2) AND (m.topic_id,m.paper_id)=(j.topic_id,j.paper_id) AND NOT m.manual`, id, requestTopic(r, ""))
		if e == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				http.Error(w, "这篇论文已有人工结论或不在主题中", 409)
				return
			}
		}
		respond(w, true, e)
	}))
	topicConfig := access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		var b struct {
			Slug, Name string
			Rule       *string
			From       string
			Threshold  float64
			Schema     catalog.Schema
		}
		if !decode(w, r, &b) {
			return
		}
		if !b.Schema.Valid() || b.Threshold <= 0.5 || b.Threshold > 1 || (b.Rule != nil && len(*b.Rule) > 4000) {
			http.Error(w, "请检查维度选项和初筛阈值", 400)
			return
		}
		if _, err := time.Parse(time.DateOnly, b.From); err != nil {
			http.Error(w, "回溯起点格式应为 YYYY-MM-DD", 400)
			return
		}
		raw, _ := json.Marshal(b.Schema)
		var id int64
		if r.URL.Path == "/api/topics" {
			b.Name = strings.TrimSpace(b.Name)
			if len(b.Slug) > 64 || !topicSlugPattern.MatchString(b.Slug) || b.Name == "" || len([]rune(b.Name)) > 100 {
				http.Error(w, "请填写主题名称，标识使用小写字母、数字和单个连字符", 400)
				return
			}
			err := s.DB.QueryRowContext(r.Context(), `INSERT INTO topics(id,slug,name,facet_schema,jev_threshold,backfill_from,screening_rule)
				VALUES($1,$2,$3,$4,$5,$6,coalesce($7,'')) ON CONFLICT(slug) DO NOTHING RETURNING id`, s.IDs.Generate().Int64(), b.Slug, b.Name, string(raw), b.Threshold, b.From, b.Rule).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "主题标识已被使用", 409)
				return
			}
			respond(w, map[string]string{"slug": b.Slug}, err)
			return
		}
		if b.Slug != "" || b.Name != "" {
			http.Error(w, "创建新主题请使用 /api/topics", 400)
			return
		}
		err := s.DB.QueryRowContext(r.Context(), "UPDATE topics SET facet_schema=$1,jev_threshold=$2,backfill_from=$3,screening_rule=coalesce($5,screening_rule) WHERE slug=$4 RETURNING id", string(raw), b.Threshold, b.From, requestTopic(r, ""), b.Rule).Scan(&id)
		respond(w, true, err)
	})
	mux.HandleFunc("POST /api/topic", topicConfig)
	mux.HandleFunc("POST /api/topics", topicConfig)
}

var topicSlugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
