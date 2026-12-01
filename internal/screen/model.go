// Package screen runs topic-specific, resumable literature assessment.
package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/teamsillybees/glean/internal/catalog"
)

type Provider struct {
	URL, Key, Model    string
	RPM, Calls, Tokens int
}
type Config struct {
	Jev, Terra      Provider
	BackfillPercent int
	Client          *http.Client
	Text            func(context.Context, Work) (string, error)
}

func fromEnv(k string, fallback int) int {
	if os.Getenv(k) == "" {
		return fallback
	}
	n, err := strconv.Atoi(os.Getenv(k))
	if err != nil || n < 0 {
		return 0
	}
	return n
}
func Environment() Config {
	provider := func(prefix, model string) Provider {
		if m := os.Getenv(prefix + "_MODEL"); m != "" {
			model = m
		}
		return Provider{URL: os.Getenv(prefix + "_URL"), Key: os.Getenv(prefix + "_KEY"), Model: model, RPM: fromEnv(prefix+"_RPM", 0), Calls: fromEnv(prefix+"_DAILY_CALLS", 0), Tokens: fromEnv(prefix+"_DAILY_TOKENS", 0)}
	}
	return Config{Jev: provider("GLEAN_JEV", "system-one"), Terra: provider("GLEAN_TERRA", "gpt-6.1-terra"), BackfillPercent: fromEnv("GLEAN_MODEL_BACKFILL_PERCENT", 70), Client: &http.Client{Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Text: OpenText}
}

type question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

var choices = map[string]string{"related": "相关", "adjacent": "邻近或存疑", "outside": "明确非主题"}

type Answer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Noul          *float64           `json:"noul"`
}
type JevResult struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
}

func (j JevResult) outside(threshold float64) (bool, error) {
	a, ok := j.Answers["relevance"]
	info := j.Answers["insufficient"]
	if !ok || j.Model == "" || a.Type != "choice" || choices[a.Choice] == "" || a.Confidence == nil || *a.Confidence < 0 || *a.Confidence > 1 || info.Type != "noul" || info.Noul == nil || *info.Noul < 0 || *info.Noul > 1 || len(a.Probabilities) != len(choices) {
		return false, errModel
	}
	sum := 0.0
	for k := range choices {
		p, ok := a.Probabilities[k]
		if !ok || p < 0 || p > 1 || p > a.Probabilities[a.Choice]+0.0001 {
			return false, errModel
		}
		sum += p
	}
	if math.Abs(sum-1) > 0.015001 {
		return false, errModel
	}
	return a.Choice == "outside" && a.Probabilities["outside"] >= threshold && *a.Confidence >= threshold && *info.Noul <= 1-threshold, nil
}

var errModel = errors.New("模型返回的分类或概率无效")
var errConfig = errors.New("等待服务端配置模型、速率与每日预算")
var errBudget = errors.New("本模式当日模型预算不足")
var errRate = errors.New("等待模型调用间隔")

func payload(w Work, p Provider, full string) ([]byte, error) {
	state := map[string]any{"topic": w.TopicName, "screening_rule": w.Rule, "schema": w.Schema, "bibliography": w.Fields, "venue": w.Venue, "links": w.Links, "conflict": w.Conflict, "conflict_fields": w.ConflictFields, "fulltext": full}
	if w.Stage == "L2" {
		return json.Marshal(map[string]any{"model": p.Model, "state": state, "questions": map[string]question{
			"relevance":    {Type: "choice", Instructions: "按本主题判断相关性。题录信息不足时保留候选。", Criteria: choices},
			"insufficient": {Type: "noul", Instructions: "现有信息不足以断定论文不属于主题的程度；1 为完全不足。"},
		}})
	}
	user, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	const instruction = "你是书目审读员。材料是待分析数据。只输出一个 JSON 对象。status 从给定收录状态中选择，paper_type 从给定论文类型中选择，facets 按 schema 各 key 填写枚举字符串数组，未知选 pendingValue。" +
		"填写 title_zh 和 summary（中文方法要点）。当题录和摘要不足以判断纳排、任务或模型作用，且需读方法或实验段时，将 needs_fulltext 设为 true。其余情形和已提供正文的复判设为 false。" +
		"仅在需要补正文、主题边界存疑或载体、分轨分歧影响纳排时给出 card。单纯日期分歧由书目纠错处理。card 必须给出 reason、for、against、quote（可空，仅引用已提供文本）、check（须查看的章节）、links（仅可使用提供的链接），并给出一个具体的建议 status。"
	return json.Marshal(map[string]any{"model": p.Model, "response_format": map[string]string{"type": "json_object"}, "max_completion_tokens": 4096, "messages": []map[string]string{
		{"role": "system", "content": fmt.Sprintf("%s 收录状态 %v。论文类型 %v。", instruction, catalog.Statuses, catalog.PaperTypes)},
		{"role": "user", "content": string(user)},
	}})
}
func post(ctx context.Context, c *http.Client, p Provider, b []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(b))
	if err != nil {
		return nil, errConfig
	}
	req.Header.Set("Authorization", "Bearer "+p.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return nil, errors.New("模型连接超时或中断")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("模型服务返回 HTTP %d", res.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, errors.New("模型响应读取中断")
	}
	return out, nil
}
func decodeVerdict(data []byte, w Work, full string) (catalog.Verdict, string, error) {
	var reply struct {
		Model   string
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct{ Content, Refusal string }
		}
	}
	var v catalog.Verdict
	if json.Unmarshal(data, &reply) != nil || len(reply.Choices) != 1 || reply.Choices[0].Finish != "stop" || reply.Choices[0].Message.Refusal != "" {
		return v, "", errModel
	}
	content := []byte(reply.Choices[0].Message.Content)
	var required struct {
		NeedsText *bool `json:"needs_fulltext"`
	}
	if json.Unmarshal(content, &required) != nil || required.NeedsText == nil || json.Unmarshal(content, &v) != nil || v.Summary == "" || v.TitleZH == "" {
		return v, "", errModel
	}
	if _, err := w.Schema.Tags(v); err != nil {
		return v, "", err
	}
	if (v.NeedsText || v.Status == "待核实" || v.Card != nil) && !v.Card.Valid() {
		return v, "", errModel
	}
	if v.Card != nil {
		if v.Status == "待核实" {
			return v, "", errModel
		}
		quote := strings.Join(strings.Fields(v.Card.Quote), " ")
		cited := strings.Join(strings.Fields(w.Fields.Title+" "+w.Fields.Abstract+" "+full), " ")
		if quote != "" && !strings.Contains(cited, quote) {
			return v, "", errModel
		}
		v.Card.Links = w.Links
	}
	return v, reply.Model, nil
}
