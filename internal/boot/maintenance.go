package boot

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/teamsillybees/glean/internal/store"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

func decode(w http.ResponseWriter, r *http.Request, body any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(body) != nil || dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "请求内容无效", 400)
		return false
	}
	return true
}
func token(r *http.Request) string {
	c, err := r.Cookie("glean_session")
	if err != nil {
		return ""
	}
	return c.Value
}

type userHandler func(http.ResponseWriter, *http.Request, store.User)

func access(s *store.Store, role string, h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		u, err := s.CurrentUser(r.Context(), token(r))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "请先登录", 401)
			return
		}
		if err != nil {
			respond(w, nil, err)
			return
		}
		if role == "maintainer" && u.Role != role {
			http.Error(w, "此操作需要维护者账号", 403)
			return
		}
		if role == "maintainer" && r.Method != "GET" && s.IDs == nil {
			http.Error(w, "服务需要配置 GLEAN_NODE_ID", 503)
			return
		}
		h(w, r, u)
	}
}
func cookie(r *http.Request, value string, age int) *http.Cookie {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	secure := r.TLS != nil || os.Getenv("GLEAN_COOKIE_SECURE") == "true" || (host != "localhost" && (ip == nil || !ip.IsLoopback()))
	return &http.Cookie{Name: "glean_session", Path: "/", Value: value, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: age}
}
func maintenance(mux *http.ServeMux, s *store.Store) {
	mux.HandleFunc("GET /api/coverage", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Coverage(r.Context(), requestTopic(r, ""))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Name, Password string }
		if !decode(w, r, &b) {
			return
		}
		v, u, err := s.Login(r.Context(), b.Name, b.Password)
		if errors.Is(err, store.ErrLogin) {
			http.Error(w, err.Error(), 401)
			return
		}
		if errors.Is(err, store.ErrThrottled) {
			http.Error(w, err.Error(), 429)
			return
		}
		if err == nil {
			http.SetCookie(w, cookie(r, v, 14*24*3600))
		}
		respond(w, u, err)
	})
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		u, err := s.CurrentUser(r.Context(), token(r))
		if errors.Is(err, sql.ErrNoRows) {
			respond(w, nil, nil)
			return
		}
		respond(w, u, err)
	})
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		err := s.Logout(r.Context(), token(r))
		http.SetCookie(w, cookie(r, "", -1))
		respond(w, true, err)
	})
	mux.HandleFunc("POST /api/plan", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		var o store.PlanOptions
		if !decode(w, r, &o) {
			return
		}
		o.Topic = requestTopic(r, o.Topic)
		if s.IDs == nil {
			http.Error(w, "服务需要配置 GLEAN_NODE_ID 才能创建任务", 503)
			return
		}
		n, err := s.Plan(r.Context(), o)
		if errors.Is(err, store.ErrPlan) || errors.Is(err, store.ErrScopes) {
			http.Error(w, err.Error(), 400)
			return
		}
		respond(w, map[string]int{"created": n}, err)
	}))
	for _, action := range []string{"pause", "resume"} {
		mux.HandleFunc("POST /api/jobs/{id}/"+action, access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id < 1 {
				http.Error(w, "任务 ID 无效", 400)
				return
			}
			err = s.Change(r.Context(), requestTopic(r, ""), id, action, r.URL.Query().Get("restart") == "true")
			if errors.Is(err, store.ErrJobState) {
				http.Error(w, err.Error(), 409)
				return
			}
			respond(w, true, err)
		}))
	}
	mux.HandleFunc("GET /api/sources", func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.DB.QueryContext(r.Context(), `SELECT ts.source,ts.path_kind,ts.selector,ts.enabled,coalesce(v.name,''),ts.update_clock,coalesce(ts.edition_year,0) FROM topic_sources ts JOIN topics t ON t.id=ts.topic_id LEFT JOIN venues v ON v.id=ts.venue_id WHERE t.slug=$1 ORDER BY ts.source,ts.selector`, requestTopic(r, ""))
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var source, kind, selector, venue, basis string
			var on bool
			var year int
			if err = rows.Scan(&source, &kind, &selector, &on, &venue, &basis, &year); err != nil {
				break
			}
			out = append(out, map[string]any{"source": source, "kind": kind, "selector": selector, "enabled": on, "venue": venue, "basis": basis, "year": year})
		}
		if err == nil {
			err = rows.Err()
		}
		respond(w, out, err)
	})
	mux.HandleFunc("POST /api/sources", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		var b struct {
			Source, Kind, Selector, Basis, Venue string
			Enabled                              bool
			Year                                 int
		}
		if !decode(w, r, &b) {
			return
		}
		if b.Selector == "" || len(b.Selector) > 2048 {
			http.Error(w, "来源范围无效", 400)
			return
		}
		if b.Kind == "volume" && (b.Year < 1900 || b.Year > time.Now().Year()+3) {
			http.Error(w, "请填写会议年份", 400)
			return
		}
		if b.Basis == "" {
			b.Basis = "published"
		}
		if b.Kind == "volume" {
			b.Basis = "edition"
		}
		if b.Basis != "updated" && b.Basis != "published" && b.Basis != "edition" {
			http.Error(w, "日期口径无效", 400)
			return
		}
		clock := map[string]string{"acl": "edition", "dblp": "edition", "openreview": "edition", "crossref": "updated", "arxiv": "updated", "pubmed": "updated", "europepmc": "updated", "semanticscholar": "published", "unpaywall": "updated", "openalex": b.Basis}
		clock["biorxiv"], clock["medrxiv"] = "published", "published"
		validKind := map[string]bool{"oai": b.Source == "arxiv" && b.Selector == "tracked-preprints", "query": b.Source == "arxiv" || b.Source == "crossref" || b.Source == "openalex" || b.Source == "semanticscholar" || b.Source == "europepmc" || b.Source == "pubmed",
			"volume": clock[b.Source] == "edition", "issn": b.Source == "openalex" || b.Source == "crossref", "doi": b.Source == "unpaywall" && b.Selector == "*"}
		validKind["feed"] = (b.Source == "biorxiv" || b.Source == "medrxiv") && b.Selector == "*"
		if !validKind[b.Kind] || clock[b.Source] != b.Basis || (b.Kind != "volume" && (b.Year != 0 || b.Basis == "edition")) {
			http.Error(w, "该来源不支持所选范围或增量日期口径", 400)
			return
		}
		tx, err := s.DB.BeginTx(r.Context(), nil)
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer tx.Rollback()
		var venueID sql.NullInt64
		if b.Venue != "" && (b.Kind == "volume" || b.Kind == "issn") {
			kind := "conference"
			if b.Kind == "issn" {
				kind = "journal"
			}
			err = tx.QueryRowContext(r.Context(), `INSERT INTO venues(id,name,kind,issns) VALUES($1,
				coalesce((SELECT name FROM venues WHERE id=glean_venue_id($2)),$2),$3,CASE WHEN $3='journal' THEN ARRAY[$4::text] ELSE '{}' END)
				ON CONFLICT(name) DO UPDATE SET issns=ARRAY(SELECT DISTINCT x FROM unnest(venues.issns||excluded.issns) x ORDER BY x)
				WHERE venues.kind=excluded.kind RETURNING id`, s.IDs.Generate().Int64(), b.Venue, kind, b.Selector).Scan(&venueID)
			if err != nil {
				respond(w, nil, err)
				return
			}
		}
		var topicID int64
		err = tx.QueryRowContext(r.Context(), `INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock,enabled,edition_year,venue_id) SELECT id,$1,$2,$3,$4,$5,NULLIF($6,0),$7 FROM topics WHERE slug=$8
  ON CONFLICT(topic_id,source,path_kind,selector) DO UPDATE SET enabled=excluded.enabled,update_clock=excluded.update_clock,edition_year=excluded.edition_year,venue_id=coalesce(excluded.venue_id,topic_sources.venue_id) RETURNING topic_id`, b.Source, b.Kind, b.Selector, b.Basis, b.Enabled, b.Year, venueID, requestTopic(r, "")).Scan(&topicID)
		if err == nil {
			err = tx.Commit()
		}
		respond(w, true, err)
	}))
}
