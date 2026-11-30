package boot_test

import (
	"database/sql"
	"encoding/json"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestUpgradeOldCursorsAndDatePrecision(t *testing.T) {
	s := testStore(t, func(db *sql.DB) {
		execSQL(t, db, "CREATE TABLE glean_migrations(name text PRIMARY KEY, applied_at timestamptz DEFAULT now())")
		for _, name := range []string{"001_collection.sql", "002_llm_agent.sql"} {
			b, e := os.ReadFile(filepath.Join("..", "store", "migrations", name))
			if e != nil {
				t.Fatal(e)
			}
			execSQL(t, db, string(b))
			execSQL(t, db, "INSERT INTO glean_migrations(name) VALUES($1)", "migrations/"+name)
		}
		execSQL(t, db, `INSERT INTO papers(id) VALUES(101);
   INSERT INTO paper_identifiers VALUES('doi','10.1234/old',101);
   INSERT INTO topic_memberships(topic_id,paper_id) VALUES(1,101);
   INSERT INTO source_observations(id,paper_id,source,source_key,link,fields,source_rank,raw,raw_digest) VALUES
   (201,101,'acl','2025.acl-short.12','https://aclanthology.org/2025.acl-short.12/','{"venue":"2025.acl-short","published":"2025-07","abstract":"Open abstract"}',1,'{}','a'),
   (202,101,'crossref','10.1234/old','https://doi.org/10.1234/old','{"venue":"Proceedings of ACL","published":"2025-07-27"}',1,'{}','b');
   INSERT INTO crawl_checkpoints(id,topic_id,source,path_kind,selector,mode,window_from,window_to,topic_since,venue_id,cursor_value)
   VALUES(301,1,'openreview','volume','ICLR.cc/2025/Conference','backfill','2025-01-01','2025-12-31','2025-01-01',3,'note-old'),
   (302,1,'acl','volume','2026.emnlp-main','backfill','2026-01-01','2026-12-31','2025-01-01',2,'');
   INSERT INTO jobs(id,checkpoint_id,status,last_error) VALUES(401,301,'failed','来源重复返回同一页或未推进游标'),(402,302,'failed','来源返回 HTTP 404')`)
	})
	countSQL(t, s.DB, "SELECT count(*) FROM jobs WHERE status='queued'", 2)
	countSQL(t, s.DB, "SELECT count(*) FROM crawl_checkpoints WHERE id=301 AND cursor_value=''", 1)
	d, e := s.Detail(t.Context(), 101)
	if e != nil || d.Published != "2025-07-27" || d.Venue != "Proceedings of ACL" || d.Track != "short" || len(d.Observations) != 2 {
		t.Fatal("旧数据迁移不符", d.Published, d.Venue, d.Track, e)
	}
}
func TestArchivedReferenceSetAndDenominator(t *testing.T) {
	if exec.Command("git", "cat-file", "-e", "8ddb861^{commit}").Run() != nil {
		t.Skip("发布包未附带历史 Git 对象")
	}
	s := testStore(t)
	set, e := s.LoadHistorical(t.Context())
	if e != nil || set.Items != 4059 {
		t.Fatal("历史集行数", set.Items, e)
	}
	r, e := s.Compare(t.Context(), set.ID, store.Comparison{})
	if e != nil || r.Totals.Eligible != 4055 || r.Totals.Found != 0 || r.Totals.Reasons["范围外"] != 4 {
		t.Fatal("默认起点分母错误", r.Totals, e)
	}
	countSQL(t, s.DB, "SELECT count(*) FROM papers", 0)
}
func TestCursorAfterIdentityBridge(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	run(t, "plan", "-source", "crossref", "-selector", "1041-4347", "-from", "2025-01-01", "-to", "2025-01-02")
	j, e := s.Claim(ctx, "")
	if e != nil || j == nil {
		t.Fatal(e)
	}
	rec := func(k string, ids ...collect.Identifier) collect.Record {
		return collect.Record{Key: k, IDs: ids, Raw: json.RawMessage(`{"key":"` + k + `"}`)}
	}
	a := collect.Identifier{Type: "doi", Value: "10.1234/a"}
	b := collect.Identifier{Type: "s2", Value: "bbbb"}
	if e = s.Complete(ctx, j, collect.Page{Records: []collect.Record{rec("old", collect.Identifier{Type: "doi", Value: "10.1234/old"}), rec("a", a), rec("b", b)}, Next: "next"}); e != nil {
		t.Fatal(e)
	}
	var anchor int64
	if e = s.DB.QueryRow("SELECT paper_id FROM paper_identifiers WHERE id_type='s2'").Scan(&anchor); e != nil {
		t.Fatal(e)
	}
	execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
	j, e = s.Claim(ctx, "")
	if e != nil || j == nil {
		t.Fatal(e)
	}
	if e = s.Complete(ctx, j, collect.Page{Records: []collect.Record{rec("bridge", a, b)}}); e != nil {
		t.Fatal(e)
	}
	rest, e := s.Papers(ctx, "llm-agent", anchor, 20)
	if e != nil || len(rest) == 0 {
		t.Fatal("翻页锚点归并后丢失余下条目", e)
	}
	d, e := s.Detail(ctx, anchor)
	if e != nil || d.ID == anchor {
		t.Fatal("原论文链接未转到保留的条目", e)
	}
}
