package collect

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type SourceError struct {
	Status  int
	Message string
	Retry   bool
	After   time.Duration
	Pending bool
}

func (e *SourceError) Error() string { return e.Message }

var errFormat = &SourceError{Message: "来源响应缺少预期字段或分页信息"}

type Config struct {
	Client                                   *http.Client
	OpenAlexKey, SemanticScholarKey, Contact string
}

type adapter struct {
	Config
	endpoint string
	read     func(context.Context, *adapter, Scope, string) (Page, error)
}

func Registry(c Config) map[string]Source {
	if c.Client == nil {
		c.Client = &http.Client{Timeout: 50 * time.Second, CheckRedirect: sourceRedirect}
	}
	return map[string]Source{
		"crossref":        &adapter{c, "https://api.crossref.org/works", crossref},
		"openalex":        &adapter{c, "https://api.openalex.org/works", openalex},
		"semanticscholar": &adapter{c, "https://api.semanticscholar.org/graph/v1/paper/search/bulk", semanticScholar},
		"openreview":      &adapter{c, "https://api2.openreview.net/notes", openreview},
		"dblp":            &adapter{c, "https://dblp.org/search/publ/api", dblp},
		"acl":             &adapter{c, "https://raw.githubusercontent.com/acl-org/acl-anthology/master/data/xml", acl},
		"pubmed":          &adapter{c, "https://eutils.ncbi.nlm.nih.gov/entrez/eutils", pubmed},
		"europepmc":       &adapter{c, "https://www.ebi.ac.uk/europepmc/webservices/rest/search", europePMC},
		"biorxiv":         &adapter{c, "https://api.biorxiv.org/details", rxiv},
		"medrxiv":         &adapter{c, "https://api.biorxiv.org/details", rxiv},
		"unpaywall":       &adapter{c, "https://api.unpaywall.org/v2", unpaywall},
		"arxiv":           &adapter{c, "https://export.arxiv.org/api/query", arxiv},
	}
}

func (a *adapter) Fetch(ctx context.Context, s Scope, cursor string) (Page, error) {
	return a.read(ctx, a, s, cursor)
}

func (a *adapter) get(ctx context.Context, endpoint string, q url.Values, s string) (*http.Response, error) {
	if len(q) != 0 {
		endpoint += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errFormat
	}
	req.Header.Set("User-Agent", "Glean/0.1 (https://github.com/TeamSillyBees/glean)")
	if s == "semanticscholar" && a.SemanticScholarKey != "" {
		req.Header.Set("x-api-key", a.SemanticScholarKey)
	}
	resp, err := a.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// net/url errors include the URL, which can contain an API key.
		return nil, &SourceError{Message: "来源连接中断或超时", Retry: true}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == 404 && (s == "acl" || s == "dblp" || s == "openreview") {
			return nil, notPublished()
		}
		return nil, &SourceError{Status: resp.StatusCode, Message: fmt.Sprintf("来源返回 HTTP %d", resp.StatusCode),
			Retry: resp.StatusCode == 202 || resp.StatusCode == 429 || resp.StatusCode == 408 || resp.StatusCode >= 500,
			After: retryAfter(resp.Header.Get("Retry-After"))}
	}
	return resp, nil
}

// Only follow HTTPS redirects within the source's official hosts. Never forward credentials across origins.
func sourceRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil || len(via) == 0 {
		return http.ErrUseLastResponse
	}
	prev := via[len(via)-1].URL
	if req.URL.Host == prev.Host {
		return nil
	}
	allowed := map[string]string{"dblp.org": "dblp", "dblp.uni-trier.de": "dblp", "export.arxiv.org": "arxiv", "arxiv.org": "arxiv", "aclanthology.org": "acl", "www.aclanthology.org": "acl"}
	if allowed[prev.Host] == "" || allowed[prev.Host] != allowed[req.URL.Host] {
		return http.ErrUseLastResponse
	}
	req.Header.Del("Authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("Referer")
	q := req.URL.Query()
	q.Del("api_key")
	req.URL.RawQuery = q.Encode()
	return nil
}

func retryAfter(value string) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 31); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(t))
	}
	return 0
}

func (a *adapter) json(ctx context.Context, s Scope, q url.Values, v any) error {
	resp, err := a.get(ctx, a.endpoint, q, s.Source)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, 64<<20))
	if err := dec.Decode(v); err != nil {
		return decodeError(err)
	}
	return nil
}

func decodeError(err error) error {
	var syntax *xml.SyntaxError
	var network net.Error
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.As(err, &network) || (errors.As(err, &syntax) && syntax.Msg == "unexpected EOF") {
		return &SourceError{Message: "来源响应未完整传输", Retry: true}
	}
	return errFormat
}

func notPublished() *SourceError {
	return &SourceError{Message: "指定卷尚未出现在来源目录，稍后复查", Retry: true, After: 24 * time.Hour, Pending: true}
}

func cursorOrStar(cursor string) string {
	if cursor == "" {
		return "*"
	}
	return cursor
}

func offsetValue(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, errFormat
	}
	return n, nil
}

const pageSize = 100

func offsetNext(first, count, total int) (string, error) {
	if total < 0 {
		return "", errFormat
	}
	if first+count >= total {
		return "", nil
	}
	if count == 0 {
		return "", errFormat
	}
	return strconv.Itoa(first + count), nil
}

func datePart(s string) string {
	if len(s) >= 10 {
		if _, err := time.Parse(time.DateOnly, s[:10]); err == nil {
			return s[:10]
		}
	}
	return ""
}

func (p *Page) add(r Record, raw json.RawMessage) error {
	if r.Key == "" || len(r.IDs) == 0 || len(raw) == 0 {
		p.reject(raw, "缺少有效来源标识")
		return nil
	}
	r.Raw = raw
	r.Title = strings.TrimSpace(r.Title)
	p.Records = append(p.Records, r)
	return nil
}
