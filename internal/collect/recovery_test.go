package collect

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestOpenReviewKeepsSiblingNotesAndAdvancesByRawCount(t *testing.T) {
	const venue = "ICLR.cc/2025/Conference"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("sort") != "number:asc" || q.Get("content.venueid") != venue {
			t.Error("目录筛选或排序发生变化")
		}
		start, n := 0, 100
		if q.Get("offset") == "100" {
			start, n = 100, 1
		} else if q.Get("offset") != "0" {
			t.Fatal("错误的页起点")
		}
		notes := make([]any, 0, n)
		for i := range n {
			if i == 3 {
				notes = append(notes, map[string]any{"id": 3434})
				continue
			}
			notes = append(notes, map[string]any{"id": fmt.Sprint(start + i), "content": map[string]any{"venueid": map[string]string{"value": venue}}})
		}
		json.NewEncoder(w).Encode(map[string]any{"notes": notes})
	}))
	defer srv.Close()
	a := Registry(Config{Client: srv.Client()})["openreview"].(*adapter)
	a.endpoint = srv.URL
	s := Scope{Kind: "volume", Source: "openreview", Selector: venue}
	first, e := a.Fetch(t.Context(), s, "")
	if e != nil || len(first.Records) != 99 || len(first.Rejected) != 1 || first.Next != "100" {
		t.Fatal("第一页错误", e)
	}
	last, e := a.Fetch(t.Context(), s, first.Next)
	if e != nil || last.Next != "" || len(last.Records) != 1 || last.Records[0].Key != "100" {
		t.Fatal("末页错误", e)
	}
}
func TestOfficialRedirectAndOAIMetadataEdit(t *testing.T) {
	from, _ := http.NewRequest("GET", "https://export.arxiv.org/api/query", nil)
	to, _ := http.NewRequest("GET", "https://arxiv.org/api/query", nil)
	if err := sourceRedirect(to, []*http.Request{from}); err != nil {
		t.Fatal("官方跳转被拒绝", err)
	}
	to.URL, _ = url.Parse("https://example.org/")
	if sourceRedirect(to, []*http.Request{from}) == nil {
		t.Fatal("允许无关主机")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("verb") != "ListRecords" || q.Get("from") != "2026-01-01" {
			t.Error("没有按 OAI 更新日期检索")
		}
		fmt.Fprint(w, `<OAI-PMH><ListRecords><record><header><datestamp>2026-01-01</datestamp></header><metadata><arXiv><id>2501.12345</id><created>2025-01-22</created><doi>10.1234/formal</doi><abstract>New metadata</abstract></arXiv></metadata></record><resumptionToken>edit-page-2</resumptionToken></ListRecords></OAI-PMH>`)
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	c := &http.Client{Transport: rewriteHost{host, srv.Client().Transport}}
	p, e := Registry(Config{Client: c})["arxiv"].Fetch(t.Context(), Scope{Source: "arxiv", Kind: "oai", From: "2026-01-01", To: "2026-01-02"}, "")
	if e != nil || p.Next != "edit-page-2" || len(p.Records) != 1 || len(p.Records[0].Relations) != 1 || p.Records[0].Relations[0].Target.Value != "10.1234/formal" {
		t.Fatal("旧预印本补登 DOI 未建立版本关联", e)
	}
}

type rewriteHost struct {
	target    *url.URL
	transport http.RoundTripper
}

func (rt rewriteHost) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.URL.Scheme, c.URL.Host = rt.target.Scheme, rt.target.Host
	return rt.transport.RoundTrip(c)
}
func TestOptionalSourceIdentifiers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "esearch.fcgi"):
			if r.URL.Query().Get("datetype") != "mdat" {
				t.Error("PubMed 增量日期错误")
			}
			fmt.Fprint(w, `{"esearchresult":{"count":"1","idlist":["123"]}}`)
		case strings.HasSuffix(r.URL.Path, "efetch.fcgi"):
			fmt.Fprint(w, `<PubmedArticleSet><PubmedArticle><MedlineCitation><PMID>123</PMID><Article><ArticleTitle>Title</ArticleTitle>
				<Journal><JournalIssue CitedMedium="Print"><PubDate><Year>2025</Year><Month>Jun</Month></PubDate></JournalIssue></Journal>
				<ArticleDate DateType="Electronic"><Year>2025</Year><Month>05</Month><Day>15</Day></ArticleDate>
			</Article></MedlineCitation><PubmedData><ArticleIdList><ArticleId IdType="doi">10.1234/abc</ArticleId></ArticleIdList></PubmedData></PubmedArticle></PubmedArticleSet>`)
		case strings.Contains(r.URL.Path, "europepmc"):
			fmt.Fprint(w, `{"resultList":{"result":[{"id":"123","source":"MED","pmid":"123","pmcid":"PMC123","doi":"10.1234/abc"}]}}`)
		default:
			fmt.Fprint(w, `{"doi":"10.1234/abc","best_oa_location":{"url_for_pdf":"https://example.org/paper.pdf","license":"cc-by"}}`)
		}
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	registry := Registry(Config{Client: &http.Client{Transport: rewriteHost{host, srv.Client().Transport}}, Contact: "research@example.org"})
	for _, source := range []string{"pubmed", "europepmc", "unpaywall"} {
		s := Scope{Source: source, Kind: "query", Selector: "ontology", Mode: "incremental", From: "2025-01-01", To: "2025-01-02", TopicSince: "2025-01-01"}
		if source == "unpaywall" {
			s.Kind = "doi"
			s.Selector = "10.1234/abc"
		}
		p, e := registry[source].Fetch(t.Context(), s, "")
		if e != nil || len(p.Records) != 1 {
			t.Fatalf("%s 没有返回书目 %v", source, e)
		}
		found := false
		for _, i := range p.Records[0].IDs {
			if i.Type == "doi" && i.Value == "10.1234/abc" {
				found = true
			}
		}
		if !found {
			t.Error(source, "缺少 DOI")
		}
		if source == "pubmed" {
			r := p.Records[0]
			if r.Published != "2025-06" || r.PrintDate != "2025-06" || r.OnlineDate != "2025-05-15" {
				t.Fatalf("PubMed 日期精度错误：%q %q %q", r.Published, r.PrintDate, r.OnlineDate)
			}
		}
	}
}
