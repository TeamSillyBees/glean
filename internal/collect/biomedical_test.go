package collect

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestRxivDatesPagesAndPublishedVersion(t *testing.T) {
	for _, source := range []string{"biorxiv", "medrxiv"} {
		t.Run(source, func(t *testing.T) {
			paths := []string{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				n := len(paths)
				license := "cc_by"
				if n == 2 {
					license = "cc_no"
				}
				fmt.Fprintf(w, `{"messages":[{"status":"ok","cursor":"%d","count":1,"total":"2"}],"collection":[{
					"server":%q,"doi":"10.1101/test","title":"Medical imaging study","authors":"A; B","version":"%d","date":"2025-04-0%d",
					"license":%q,"jatsxml":"https://www.%s.org/content/early/test.source.xml","abstract":"Abstract","category":"medical imaging",
					"published":"10.1234/FORMAL"}]}`, n-1, source, n, n, license, source)
			}))
			defer srv.Close()
			host, _ := url.Parse(srv.URL)
			api := Registry(Config{Client: &http.Client{Transport: rewriteHost{host, srv.Client().Transport}}})[source]
			s := Scope{Source: source, Kind: "feed", Selector: "*", From: "2025-04-01", To: "2025-04-02"}
			cursor := ""
			for i := 1; i <= 2; i++ {
				p, e := api.Fetch(t.Context(), s, cursor)
				if e != nil || len(p.Records) != 1 || (p.Next != "") != (i == 1) {
					t.Fatalf("分页 %d: %v", i, e)
				}
				r := p.Records[0]
				if r.PreprintDate != fmt.Sprintf("2025-04-0%d", i) || r.Title == "" || r.Version != fmt.Sprintf("v%d", i) || !slices.Equal(r.Authors, []string{"A", "B"}) ||
					!slices.Equal(r.IDs, []Identifier{{"doi", "10.1101/test"}}) || !slices.Equal(r.Relations, []Relation{{"preprint_of", Identifier{"doi", "10.1234/formal"}}}) ||
					(r.OpenURL != "") != (i == 1) || PublicLicense(r.License) != (i == 1) {
					t.Fatal("预印本日期、版本、许可或出版关联错误", i)
				}
				cursor = p.Next
			}
			base := "/details/" + source + "/2025-04-01/2025-04-02/"
			if !slices.Equal(paths, []string{base + "0/json", base + "1/json"}) {
				t.Fatal(paths)
			}
		})
	}
}

func TestPubmedOversizeDayResumesDisjointUIDRanges(t *testing.T) {
	var windows []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "efetch.fcgi") {
			fmt.Fprint(w, `<PubmedArticleSet><PubmedArticle><MedlineCitation><PMID>42</PMID></MedlineCitation></PubmedArticle></PubmedArticleSet>`)
			return
		}
		q := r.URL.Query()
		if q.Get("datetype") != "mdat" || q.Get("mindate") != "2025/04/02" || !strings.Contains(q.Get("term"), "2025/01/01[dp]") {
			t.Error("日期或回溯起点错误")
		}
		term := q.Get("term")
		windows = append(windows, term)
		switch {
		case strings.Contains(term, "1:1073741824[uid]"):
			fmt.Fprint(w, `{"esearchresult":{"count":"1","idlist":["42"]}}`)
		case strings.Contains(term, "1073741825:2147483647[uid]"):
			fmt.Fprint(w, `{"esearchresult":{"count":"0","idlist":[]}}`)
		default:
			fmt.Fprint(w, `{"esearchresult":{"count":"10001","idlist":["42"]}}`)
		}
	}))
	defer srv.Close()
	a := adapter{endpoint: srv.URL, Config: Config{Client: srv.Client()}}
	s := Scope{Source: "pubmed", Kind: "query", Selector: "test", Mode: "incremental", TopicSince: "2025-01-01", From: "2025-04-02", To: "2025-04-02"}
	p, e := pubmed(t.Context(), &a, s, "")
	if e != nil || p.Next == "" || !p.AdvancedRange {
		t.Fatal("单日超限没有保存子范围", e)
	}
	p, e = pubmed(t.Context(), &a, s, p.Next)
	if e != nil || len(p.Records) != 1 || p.Records[0].Key != "42" || p.Next == "" {
		t.Fatal("未找到左区间记录", e)
	}
	p, e = pubmed(t.Context(), &a, s, p.Next)
	if e != nil || len(p.Records) != 0 || p.Next != "" || len(windows) != 3 {
		t.Fatal("未走完两个区间", e)
	}
}

func TestEuropePMCCursorAndPreprintRelation(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		pages = append(pages, q.Get("cursorMark"))
		if !strings.Contains(q.Get("query"), "UPDATE_DATE:[2025-04-02 TO 2025-04-02] AND FIRST_PDATE:[2025-01-01 TO") {
			t.Error("增量日期错误")
		}
		if len(pages) == 1 {
			fmt.Fprint(w, `{"hitCount":2,"nextCursorMark":"next","resultList":{"result":[{"id":"PPR1","source":"PPR","firstPublicationDate":"2025-03-01",
				"bookOrReportDetails":{"publisher":"medRxiv"},"commentCorrectionList":{"commentCorrection":[{"type":"Preprint of","source":"MED","id":"42"}]}}]}}`)
		} else {
			json.NewEncoder(w).Encode(map[string]any{"hitCount": 2, "resultList": map[string]any{"result": []any{map[string]string{"source": "MED", "id": "42"}}}})
		}
	}))
	defer srv.Close()
	a := adapter{endpoint: srv.URL, Config: Config{Client: srv.Client()}}
	s := Scope{Source: "europepmc", Mode: "incremental", Selector: "test", From: "2025-04-02", To: "2025-04-02", TopicSince: "2025-01-01"}
	p, e := europePMC(t.Context(), &a, s, "")
	if e != nil || p.Next != "next" || len(p.Records) != 1 {
		t.Fatal(e, p.Next)
	}
	r := p.Records[0]
	if r.Venue != "medRxiv" || r.PreprintDate != "2025-03-01" || !slices.Equal(r.Relations, []Relation{{"preprint_of", Identifier{"pmid", "42"}}}) {
		t.Fatal("预印本关系错误")
	}
	p, e = europePMC(t.Context(), &a, s, p.Next)
	if e != nil || len(p.Records) != 1 || !slices.Contains(p.Records[0].IDs, Identifier{"pmid", "42"}) || p.Next != "" || !slices.Equal(pages, []string{"*", "next"}) {
		t.Fatal("MED 续页错误", e)
	}
}
