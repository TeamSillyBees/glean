package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Reading struct {
	Paper   string    `json:"paper"`
	Reading string    `json:"reading"`
	Tags    []string  `json:"tags"`
	Updated time.Time `json:"updated"`
}
type SavedView struct {
	Name    string    `json:"name"`
	Filters Filters   `json:"filters"`
	Updated time.Time `json:"updated"`
}
type Personal struct {
	Papers []Reading   `json:"papers"`
	Views  []SavedView `json:"views"`
}

func (s *Store) Personal(ctx context.Context, user int64) (Personal, error) {
	p := Personal{[]Reading{}, []SavedView{}}
	rows, err := s.DB.QueryContext(ctx, "SELECT paper_id::text,reading,tags,updated_at FROM user_paper_states WHERE user_id=$1", user)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var x Reading
		if err = rows.Scan(&x.Paper, &x.Reading, pq.Array(&x.Tags), &x.Updated); err != nil {
			rows.Close()
			return p, err
		}
		p.Papers = append(p.Papers, x)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return p, err
	}
	rows, err = s.DB.QueryContext(ctx, "SELECT name,filters,updated_at FROM user_saved_views WHERE user_id=$1 ORDER BY name", user)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var x SavedView
		var raw []byte
		if err = rows.Scan(&x.Name, &raw, &x.Updated); err != nil {
			return p, err
		}
		if err = json.Unmarshal(raw, &x.Filters); err != nil {
			return p, err
		}
		p.Views = append(p.Views, x)
	}
	return p, rows.Err()
}
func (s *Store) MergePersonal(ctx context.Context, user int64, p Personal) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, x := range p.Papers {
		if _, e := strconv.ParseInt(x.Paper, 10, 64); e != nil || x.Updated.IsZero() || !slices.Contains([]string{"未读", "在读", "已读", "已隐藏"}, x.Reading) || len(x.Tags) > 64 {
			return ErrInput
		}
		for _, t := range x.Tags {
			if strings.TrimSpace(t) == "" || len(t) > 120 {
				return ErrInput
			}
		}
		var id int64
		err = tx.QueryRowContext(ctx, "SELECT coalesce(merged_into,id) FROM papers WHERE id=$1 FOR SHARE", x.Paper).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInput
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO user_paper_states VALUES($1,$2,$3,coalesce($4::text[],'{}'),least($5,clock_timestamp()))
       ON CONFLICT(user_id,paper_id) DO UPDATE SET reading=excluded.reading,tags=excluded.tags,updated_at=excluded.updated_at
       WHERE user_paper_states.updated_at<excluded.updated_at`, user, id, x.Reading, pq.Array(x.Tags), x.Updated)
		if err != nil {
			return err
		}
	}
	for _, v := range p.Views {
		if !validName(v.Name) || v.Updated.IsZero() || v.Filters.validate() != nil {
			return ErrInput
		}
		b, err := json.Marshal(v.Filters)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO user_saved_views VALUES($1,$2,$3,least($4,clock_timestamp())) ON CONFLICT(user_id,name)
       DO UPDATE SET filters=excluded.filters,updated_at=excluded.updated_at WHERE user_saved_views.updated_at<excluded.updated_at`, user, v.Name, string(b), v.Updated)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
