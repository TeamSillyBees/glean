package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/teamsillybees/glean/internal/catalog"
)

func TestAgreementWithTopicSpecificPendingValue(t *testing.T) {
	const pending = "尚未判定的方法"
	dimensions := []catalog.Dimension{{Key: "method", Pending: pending}}
	agreement := map[string]Agreement{}
	for _, tc := range []struct {
		status                 string
		want, got, differences []string
	}{
		{"明确非主题", []string{"检索"}, []string{"生成"}, []string{"status"}},
		{"特殊分轨", []string{"检索", pending}, []string{"生成"}, nil},
		{"特殊分轨", []string{"检索"}, []string{"生成", pending}, nil},
		{"特殊分轨", []string{"检索", "生成"}, []string{"生成", "检索"}, nil},
	} {
		item := ComparedItem{Expected: map[string][]string{
			"topic_status": {"已核相关或参考"}, "publication_eligibility": {"特殊分轨"}, "eligibility": {"符合"}, "method": tc.want,
		}}
		item.compareVerdict(catalog.Verdict{Status: tc.status, Facets: map[string][]string{"method": tc.got}}, dimensions, agreement)
		if !slices.Equal(item.Differences, tc.differences) {
			t.Errorf("%s，参照 %v，本轮 %v，分歧 %v，期望 %v", tc.status, tc.want, tc.got, item.Differences, tc.differences)
		}
	}
	want := map[string]Agreement{"status": {Equal: 3, Compared: 4}, "method": {Equal: 1, Compared: 1}}
	if !maps.Equal(agreement, want) {
		t.Errorf("一致率计数 %v，期望 %v", agreement, want)
	}
}

func TestBiomedicalHistoricalVerdicts(t *testing.T) {
	for _, tc := range []struct {
		topic  string
		legacy map[string][]string
		want   string
	}{
		{"biomed-ai", map[string][]string{"collection": {"正式纳入"}}, "正式纳入"},
		{"biomed-ai", map[string][]string{"collection": {"范围外"}, "biomedical_domains": {"非生物医学"}}, "明确非主题"},
		{"biomed-ai", map[string][]string{"collection": {"范围外"}, "display_scope": {"会议 · CCF B"}}, "发表门槛之外"},
		{"biomed-ai", map[string][]string{"collection": {"范围外"}, "topic_status": {"文类范围外（未核读内容）"}, "paper_type": {"新闻/评论"}}, "撤稿或非研究背景"},
		{"biomed-ai", map[string][]string{"collection": {"范围外"}, "topic_status": {"待核"}}, ""},
		{"biomed-worldmodel", map[string][]string{"inclusion_status": {"邻近工作（已区分）"}}, "邻近工作或方法对照"},
		{"biomed-worldmodel", map[string][]string{"inclusion_status": {"撤回/撤稿记录"}}, "撤稿或非研究背景"},
		{"biomed-worldmodel", map[string][]string{"inclusion_status": {"已读摘要／发表资格待核"}}, ""},
	} {
		got := acceptable(historicalExpected(tc.topic, tc.legacy))
		if (tc.want == "" && len(got) != 0) || (tc.want != "" && !slices.Equal(got, []string{tc.want})) {
			t.Errorf("%s 历史字段 %v，映射为 %v，期望 %q", tc.topic, tc.legacy, got, tc.want)
		}
	}
	legacy := map[string][]string{"inclusion_status": {"邻近工作（已区分）"}, "roles": {"原始标注"}, "display_roles": {"邻近任务与静态指标"}, "display_scale": {"领域待核"}}
	item := ComparedItem{Expected: historicalExpected("biomed-worldmodel", legacy)}
	dims := []catalog.Dimension{{Key: "roles", Pending: "职责待核"}, {Key: "scale", Pending: "领域待核"}}
	verdict := catalog.Verdict{Status: "邻近工作或方法对照", Facets: map[string][]string{"roles": {"邻近任务与静态指标"}, "scale": {"患者、疾病与人群"}}}
	agreement := map[string]Agreement{}
	item.compareVerdict(verdict, dims, agreement)
	if !maps.Equal(agreement, map[string]Agreement{"status": {Compared: 1, Equal: 1}, "roles": {Compared: 1, Equal: 1}}) {
		t.Fatalf("世界模型展示维度或待核分母错误 %v", agreement)
	}
}

func TestBiomedicalReferenceLinks(t *testing.T) {
	for _, tc := range []struct {
		link, explicitDOI string
		want              map[string]string
	}{
		{"https://europepmc.org/article/MED/42?pdf=1", "", map[string]string{"epmc": "MED/42", "pmid": "42"}},
		{"https://www.europepmc.org/article/PMC/PMC1234/", "", map[string]string{"epmc": "PMC/PMC1234", "pmcid": "PMC1234"}},
		{"https://europepmc.org/article/AGR/IND609151393", "", map[string]string{"epmc": "AGR/IND609151393"}},
		{"https://europepmc.org/article/PPR/PPR964528", "", map[string]string{"epmc": "PPR/PPR964528"}},
		{"https://www.medrxiv.org/content/10.1101/123v1", "", map[string]string{"doi": "10.1101/123"}},
		{"https://biorxiv.org/content/10.64898/2026.09.26.754619v12.full.pdf", "", map[string]string{"doi": "10.64898/2026.09.26.754619"}},
		{"https://medrxiv.org/content/10.1101/2025.01.13.24319196v1", "10.1186/s12984-025-01771-0", map[string]string{"doi": "10.1186/s12984-025-01771-0"}},
		{"https://europepmc.org/search?query=123", "", nil},
		{"https://www.medrxiv.org/collection/123", "", nil},
	} {
		r := Reference{Link: tc.link, IDs: map[string]string{"doi": tc.explicitDOI}}
		identity(&r)
		if !maps.Equal(r.IDs, tc.want) {
			t.Errorf("%s 得到 %v，期望 %v", tc.link, r.IDs, tc.want)
		}
	}
}
