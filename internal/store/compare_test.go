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
