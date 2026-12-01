package boot

import (
	"errors"
	"github.com/teamsillybees/glean/internal/store"
	"net/http"
)

func references(mux *http.ServeMux, s *store.Store) {
	mux.HandleFunc("GET /api/references", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		v, e := s.Sets(r.Context(), requestTopic(r, ""))
		respond(w, v, e)
	}))
	mux.HandleFunc("POST /api/references/historical", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		v, e := s.LoadHistorical(r.Context(), requestTopic(r, ""))
		if errors.Is(e, store.ErrBaseline) {
			http.Error(w, e.Error(), 422)
			return
		}
		respond(w, v, e)
	}))
	mux.HandleFunc("POST /api/references", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		var b struct {
			Name  string
			Items []store.Reference
		}
		if !decode(w, r, &b) {
			return
		}
		v, e := s.LoadReferences(r.Context(), requestTopic(r, ""), b.Name, "维护者导入", b.Items)
		respond(w, v, e)
	}))
	mux.HandleFunc("POST /api/references/{id}/report", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, u store.User) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var b store.Comparison
		if !decode(w, r, &b) {
			return
		}
		b.Search.Topic = requestTopic(r, b.Search.Topic)
		b.Search.UserID = u.ID
		b.Search.Marks = nil
		v, e := s.Compare(r.Context(), id, b)
		respond(w, v, e)
	}))
	mux.HandleFunc("POST /api/references/{id}/import", access(s, "maintainer", func(w http.ResponseWriter, r *http.Request, _ store.User) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		n, e := s.PlanHistory(r.Context(), requestTopic(r, ""), id)
		respond(w, map[string]int{"created": n}, e)
	}))
}
