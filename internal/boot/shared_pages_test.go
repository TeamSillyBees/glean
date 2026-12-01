package boot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/worker"
)

type catalogueSource func(string) collect.Page

func (f catalogueSource) Fetch(_ context.Context, _ collect.Scope, cursor string) (collect.Page, error) {
	return f(cursor), nil
}

func TestSharedCursorRestartAndBackoff(t *testing.T) {
	for _, source := range []string{"crossref", "openalex"} {
		t.Run(source, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			const ai, world, issn = "biomed-ai", "biomed-worldmodel", "1740-1526"
			const date = "2025-04-01"
			var cursors []string
			catalogue := catalogueSource(func(cursor string) collect.Page {
				cursors = append(cursors, cursor)
				key := fmt.Sprintf("10.1234/study-%d", len(cursors))
				p := collect.Page{Records: []collect.Record{{Key: key, IDs: []collect.Identifier{{Type: "doi", Value: key}}, Raw: json.RawMessage(`{}`)}}}
				if cursor == "" {
					p.Next = fmt.Sprintf("session-%d", len(cursors))
				}
				return p
			})
			w := worker.Worker{Store: s, Sources: map[string]collect.Source{source: catalogue}}
			step := func(want bool) {
				t.Helper()
				if worked, err := w.Step(ctx, "backfill"); err != nil || worked != want {
					t.Fatalf("处理任务 = %t，期望 %t，错误 %v", worked, want, err)
				}
			}
			plan := func(topic string) int64 {
				t.Helper()
				run(t, "plan", "-topic", topic, "-source", source, "-selector", issn, "-from", date, "-to", date)
				var jobID int64
				if err := s.DB.QueryRow(`SELECT j.id FROM jobs j JOIN crawl_checkpoints c ON c.id=j.checkpoint_id
					JOIN topics t ON t.id=c.topic_id WHERE t.slug=$1 AND c.source=$2`, topic, source).Scan(&jobID); err != nil {
					t.Fatal(err)
				}
				return jobID
			}
			allowRequest := func() { execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source=$1", source) }
			a := plan(ai)
			step(true)
			if err := s.Change(ctx, ai, a, "pause", false); err != nil {
				t.Fatal(err)
			}
			plan(world)
			allowRequest()
			step(true)
			allowRequest()
			step(true)
			if !slices.Equal(cursors, []string{"", "", "session-2"}) {
				t.Fatal("第二个主题使用了已中断的分页会话", cursors)
			}

			// A finished equivalent window now exists. An explicit restart must still read upstream.
			if err := s.Change(ctx, ai, a, "resume", true); err != nil {
				t.Fatal(err)
			}
			execSQL(t, s.DB, "UPDATE source_slots SET available_at='2100-01-01' WHERE source=$1", source)
			step(false)
			allowRequest()
			step(true)
			allowRequest()
			step(true)
			if !slices.Equal(cursors, []string{"", "", "session-2", "", "session-4"}) {
				t.Fatal("从首页重读未使用新的上游会话", cursors)
			}

			// A third topic can copy the entire completed sequence while another request owns the slot.
			execSQL(t, s.DB, `INSERT INTO topics(id,slug,name,backfill_from) VALUES(3,'third','第三主题','2025-03-01')`)
			execSQL(t, s.DB, `INSERT INTO topic_sources(topic_id,source,path_kind,selector,venue_id,update_clock)
				SELECT 3,source,path_kind,selector,venue_id,update_clock FROM topic_sources s JOIN topics t ON t.id=s.topic_id
				WHERE t.slug=$1 AND s.source=$2 AND s.selector=$3`, ai, source, issn)
			plan("third")
			execSQL(t, s.DB, "UPDATE source_slots SET claim_id=88,available_at='2100-01-01' WHERE source=$1", source)
			w.Sources = nil
			step(true)
			if len(cursors) != 5 {
				t.Fatal("复制完整窗口时发起了网络请求", cursors)
			}
			countSQL(t, s.DB, "SELECT count(*) FROM source_slots WHERE claim_id=88 AND available_at='2100-01-01'", 1)
			countSQL(t, s.DB, `SELECT count(*) FROM jobs j JOIN crawl_checkpoints c ON c.id=j.checkpoint_id
				WHERE c.topic_id=3 AND j.status='done' AND c.pages=2 AND c.records=2 AND c.cursor_value=''`, 1)
			countSQL(t, s.DB, "SELECT count(*) FROM topic_memberships WHERE topic_id=3", 2)
		})
	}
}

func TestRejectedCursorPageRequiresNewRequest(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	const source = "crossref"
	var cursors []string
	catalogue := catalogueSource(func(cursor string) collect.Page {
		cursors = append(cursors, cursor)
		if cursor == "" {
			return collect.Page{Next: "next", Scanned: 1}
		}
		return collect.Page{Rejected: []collect.Rejected{{Reason: "缺少标识", Raw: json.RawMessage(`{}`)}}}
	})
	w := worker.Worker{Store: s, Sources: map[string]collect.Source{source: catalogue}}
	step := func() {
		t.Helper()
		execSQL(t, s.DB, "UPDATE source_slots SET available_at=now() WHERE source='crossref'")
		if worked, err := w.Step(ctx, "backfill"); err != nil || !worked {
			t.Fatal(err)
		}
	}
	for _, topic := range []string{"biomed-ai", "biomed-worldmodel"} {
		run(t, "plan", "-topic", topic, "-source", source, "-selector", "1740-1526", "-from", "2025-04-01", "-to", "2025-04-01")
		step()
		step()
	}
	if !slices.Equal(cursors, []string{"", "next", "", "next"}) {
		t.Fatal("含未解析记录的窗口被当作完整窗口复用", cursors)
	}
}
