package boot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/teamsillybees/glean/internal/store"
)

// Handler serves the workbench, public catalogue and authenticated maintenance routes.
func Handler(s *store.Store) http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"/api/papers", "/api/checkpoints"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			topic := requestTopic(r, "")
			var before int64
			limit := 50
			var err error
			if q.Has("before") {
				before, err = strconv.ParseInt(q.Get("before"), 10, 64)
				if err != nil || before < 1 {
					http.Error(w, "before 需要有效的条目 ID", 400)
					return
				}
			}
			if q.Has("limit") {
				limit, err = strconv.Atoi(q.Get("limit"))
				if err != nil || limit < 1 || limit > 200 {
					http.Error(w, "limit 取值为 1 到 200", 400)
					return
				}
			}
			var data any
			if path == "/api/papers" && hasFilters(q) {
				var result store.SearchResult
				req := store.SearchRequest{Topic: topic, Filters: queryFilters(q), Limit: limit, Cursor: q.Get("cursor")}
				if !searchSession(w, r, s, &req) {
					return
				}
				result, err = s.Search(r.Context(), req)
				data = result.Papers
				if result.Next != "" {
					w.Header().Set("X-Next-Cursor", result.Next)
				}
			} else if path == "/api/papers" {
				data, err = s.Papers(r.Context(), topic, before, limit)
			} else {
				data, err = s.Checkpoints(r.Context(), topic, before, limit, q.Get("interrupted") == "true")
			}
			respond(w, data, err)
		})
	}
	mux.HandleFunc("GET /api/papers/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			http.Error(w, "论文 ID 无效", 400)
			return
		}
		data, err := s.Detail(r.Context(), requestTopic(r, ""), id)
		respond(w, data, err)
	})
	maintenance(mux, s)
	workbench(mux, s)
	references(mux, s)
	mux.Handle("GET /", http.FileServer(http.Dir("web/dist")))
	return http.NewCrossOriginProtection().Handler(mux)
}

func respond(w http.ResponseWriter, data any, err error) {
	if errors.Is(err, store.ErrInput) {
		http.Error(w, err.Error(), 400)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "找不到对应记录", 404)
		return
	}
	if err != nil {
		http.Error(w, "读取数据库失败", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(data)
}

func serve(ctx context.Context, s *store.Store, addr string) error {
	server := http.Server{Addr: addr, Handler: Handler(s), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
	})
	err := server.ListenAndServe()
	if !stop() {
		<-done
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if err != nil {
		return errors.New("HTTP 服务启动失败，请检查监听地址与端口")
	}
	return nil
}
