// Package catalog defines the shared vocabulary used by screening and the workbench.
package catalog

import (
	"errors"
	"slices"
	"strings"
)

var Statuses = []string{"正式纳入", "预印本候选", "特殊分轨", "邻近工作或方法对照", "发表门槛之外", "待核实", "明确非主题", "撤稿或非研究背景"}
var PaperTypes = []string{"原创研究", "系统或资源论文", "Benchmark", "综述", "观点", "其他文献", "待核"}
var ErrClassification = errors.New("分类字段或维度不符合主题配置")

type Schema struct {
	Version    string      `json:"version"`
	Dimensions []Dimension `json:"dimensions"`
}
type Dimension struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Multi       bool   `json:"multiSelect"`
	Searchable  bool   `json:"searchable,omitempty"`
	Pending     string `json:"pendingValue"`
	Options     []struct {
		Value string `json:"value"`
	} `json:"options,omitempty"`
	Groups []struct {
		Label   string   `json:"label"`
		Options []string `json:"options"`
	} `json:"groups,omitempty"`
}

func (d Dimension) Values() []string {
	var out []string
	for _, o := range d.Options {
		out = append(out, o.Value)
	}
	for _, g := range d.Groups {
		out = append(out, g.Options...)
	}
	return out
}

type Verdict struct {
	Status    string              `json:"status"`
	Type      string              `json:"paper_type"`
	Facets    map[string][]string `json:"facets"`
	TitleZH   string              `json:"title_zh"`
	Summary   string              `json:"summary"`
	NeedsText bool                `json:"needs_fulltext"`
	Card      *Card               `json:"card,omitempty"`
	Depth     string              `json:"depth,omitempty"`
}
type Card struct {
	Reason  string   `json:"reason"`
	For     string   `json:"for"`
	Against string   `json:"against"`
	Quote   string   `json:"quote"`
	Check   string   `json:"check"`
	Links   []string `json:"links"`
}

func (s Schema) Pending(status string) Verdict {
	v := Verdict{Status: status, Type: "待核", Facets: map[string][]string{}}
	for _, d := range s.Dimensions {
		v.Facets[d.Key] = []string{d.Pending}
	}
	return v
}
func (s Schema) Tags(v Verdict) ([]string, error) {
	if !slices.Contains(Statuses, v.Status) || !slices.Contains(PaperTypes, v.Type) || len(v.Facets) != len(s.Dimensions) {
		return nil, ErrClassification
	}
	var tags []string
	for _, d := range s.Dimensions {
		values := v.Facets[d.Key]
		if len(values) == 0 || (!d.Multi && len(values) != 1) || (len(values) > 1 && slices.Contains(values, d.Pending)) {
			return nil, ErrClassification
		}
		for i, x := range values {
			if !slices.Contains(d.Values(), x) || slices.Contains(values[:i], x) {
				return nil, ErrClassification
			}
			tags = append(tags, d.Key+":"+x)
		}
	}
	return tags, nil
}
func (c *Card) Valid() bool {
	return c != nil && strings.TrimSpace(c.For) != "" && strings.TrimSpace(c.Against) != "" && strings.TrimSpace(c.Reason) != "" && strings.TrimSpace(c.Check) != ""
}

func (s Schema) Valid() bool {
	if strings.TrimSpace(s.Version) == "" || len(s.Dimensions) == 0 || len(s.Dimensions) > 20 {
		return false
	}
	keys := map[string]bool{"status": true, "publication": true, "scope": true, "venue": true, "track": true, "type": true, "depth": true, "source": true, "evidence": true, "reading": true, "tag": true}
	for _, d := range s.Dimensions {
		if strings.TrimSpace(d.Key) != d.Key || len(d.Key) > 80 || d.Key == "" || strings.Contains(d.Key, ":") || keys[d.Key] || strings.TrimSpace(d.Label) == "" || strings.TrimSpace(d.Description) == "" || d.Pending == "" {
			return false
		}
		keys[d.Key] = true
		values := d.Values()
		if len(values) > 256 || !slices.Contains(values, d.Pending) {
			return false
		}
		for i, x := range values {
			if strings.TrimSpace(x) == "" || len(x) > 500 || slices.Contains(values[:i], x) {
				return false
			}
		}
	}
	return true
}
