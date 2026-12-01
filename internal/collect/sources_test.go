package collect

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSourcePages(t *testing.T) {
	tests := []struct {
		source, kind, selector, cursor string
		param, value, body             string
		key, next                      string
		id                             Identifier
	}{
		{"crossref", "issn", "1041-4347", "saved", "cursor", "saved",
			`{"message":{"next-cursor":"also-on-last-page","items":[{"DOI":"10.1234/A","title":["A"],"published-print":{"date-parts":[[2025,2]]}}]}}`,
			"10.1234/a", "", Identifier{"doi", "10.1234/a"}},
		{"openalex", "issn", "1041-4347", "second", "cursor", "second",
			`{"meta":{"next_cursor":"next"},"results":[{"id":"https://openalex.org/W123","type":"article","publication_date":"2025-07","doi":"https://doi.org/10.1234/A","abstract_inverted_index":{"graph":[1],"A":[0]}}]}`,
			"W123", "next", Identifier{"doi", "10.1234/a"}},
		{"semanticscholar", "query", "ontology", "bulk-2", "token", "bulk-2",
			`{"token":"bulk-3","data":[{"paperId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","externalIds":{"DOI":"10.1234/A","ArXiv":"2501.01234v2"}}]}`,
			strings.Repeat("a", 40), "bulk-3", Identifier{"doi", "10.1234/a"}},
		{"dblp", "volume", "db/conf/esws/eswc2025-1.bht", "1", "q", "toc:db/conf/esws/eswc2025-1.bht:",
			`{"result":{"status":{"@code":"200"},"hits":{"@first":"1","@total":"3","hit":[{"info":{"key":"conf/esws/A25","year":"2025","title":"A"}}]}}}`,
			"conf/esws/A25", "2", Identifier{"dblp", "conf/esws/A25"}},
		{"openreview", "volume", "ICLR.cc/2025/Conference", "100", "offset", "100",
			`{"notes":[{"id":"note-B","pdate":1735689600000,"content":{"title":{"value":"A"},"venueid":{"value":"ICLR.cc/2025/Conference"},"venue":{"value":"ICLR 2025 Poster"}}}]}`,
			"note-B", "", Identifier{"openreview", "note-B"}},
		{"acl", "volume", "2025.findings-acl", "", "", "",
			`<collection id="2025.findings"><volume id="other"><paper id="1"/></volume><volume id="acl"><meta><year>2025</year><month>July</month></meta><paper id="1"><title>A <fixed-case>KG</fixed-case> paper</title><doi>10.1234/A</doi></paper></volume></collection>`,
			"2025.findings-acl.1", "", Identifier{"acl", "2025.findings-acl.1"}},
		{"arxiv", "query", "all:ontology", "1", "start", "1",
			`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:o="http://a9.com/-/spec/opensearch/1.1/" xmlns:a="http://arxiv.org/schemas/atom"><o:startIndex>1</o:startIndex><o:totalResults>3</o:totalResults><entry><updated>2025-02-01T00:00:00Z</updated><id>http://arxiv.org/abs/2501.01234v2</id><published>2025-01-01T00:00:00Z</published><a:doi>10.1234/A</a:doi></entry></feed>`,
			"2501.01234", "2", Identifier{"arxiv", "2501.01234"}},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if tt.param != "" && q.Get(tt.param) != tt.value {
					t.Errorf("%s = %q", tt.param, q.Get(tt.param))
				}
				switch tt.source {
				case "crossref":
					want := "from-index-date:2025-02-01,until-index-date:2025-02-02,from-pub-date:2025-01-01,issn:1041-4347"
					if q.Get("filter") != want || q.Has("query.bibliographic") {
						t.Error("期刊增量应按索引时间与 ISSN 拉取")
					}
				case "openalex":
					if q.Has("search") || !strings.Contains(q.Get("filter"), "locations.source.issn:1041-4347") {
						t.Error("ISSN 拉取混入了关键词或缺少期刊条件")
					}
				case "semanticscholar":
					if q.Get("publicationDateOrYear") != "2025-02-01:2025-02-02" {
						t.Error("日期范围不匹配")
					}
				case "arxiv":
					if q.Get("search_query") != tt.selector || q.Get("sortBy") != "lastUpdatedDate" || q.Get("sortOrder") != "descending" {
						t.Error("增量应按修订时间扫描，包括早期首发的预印本")
					}
				case "acl":
					if r.URL.Path != "/2025.findings.xml" {
						t.Error("请求的卷文件错误")
					}
				case "openreview":
					if q.Get("content.venueid") != tt.selector {
						t.Error("应按录用 venueid 取目录")
					}
				}
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			a := Registry(Config{Client: server.Client()})[tt.source].(*adapter)
			a.endpoint = server.URL
			s := Scope{Source: tt.source, Kind: tt.kind, Selector: tt.selector, Mode: "incremental", From: "2025-02-01", To: "2025-02-02", TopicSince: "2025-01-01"}
			p, err := a.Fetch(t.Context(), s, tt.cursor)
			if err != nil || len(p.Records) != 1 || p.Next != tt.next {
				t.Fatalf("记录数 %d，下一页 %q，错误 %v", len(p.Records), p.Next, err)
			}
			r := p.Records[0]
			if r.Key != tt.key || !slices.Contains(r.IDs, tt.id) || !json.Valid(r.Raw) {
				t.Fatalf("记录标识 %v，来源标识 %v", r.Key, r.IDs)
			}
			switch tt.source {
			case "arxiv":
				if r.Version != "v2" || r.PreprintDate != "2025-01-01" || slices.Contains(r.IDs, Identifier{"doi", "10.1234/a"}) || !slices.Contains(r.Relations, Relation{"preprint_of", Identifier{"doi", "10.1234/a"}}) {
					t.Error("正式版 DOI 应关联到预印本，保留 v2")
				}
			case "semanticscholar":
				if slices.Contains(r.IDs, Identifier{"arxiv", "2501.01234"}) || !slices.Contains(r.Relations, Relation{"has_preprint", Identifier{"arxiv", "2501.01234"}}) {
					t.Error("索引里的正式版被当成了预印本")
				}
			case "acl":
				if r.Title != "A KG paper" || r.Published != "2025-07" || r.OnlineDate != "2025-07" || r.Venue != "ACL" || r.Track != "Findings" {
					t.Error("卷信息或带标记的题名解析错误")
				}
			case "crossref":
				if r.PrintDate != "2025-02" || r.OnlineDate != "" {
					t.Error("出版时间类型或精度改变")
				}
			case "openalex":
				if r.Abstract != "A graph" || r.OnlineDate != "2025-07" || r.PreprintDate != "" {
					t.Error("摘要或在线日期解析错误")
				}
			case "openreview":
				if r.OnlineDate != "2025-01-01" {
					t.Error("录用条目的公开日期解析错误")
				}
			}
		})
	}
}

func TestInterruptedOrInvalidResponseIsNotAnEmptyPage(t *testing.T) {
	for _, tt := range []struct {
		status int
		body   string
		retry  bool
	}{{429, "private upstream text", true}, {200, `{"meta":{}, "results":[`, true}, {200, "{}", false}, {403, "private upstream text", false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(tt.status)
			fmt.Fprint(w, tt.body)
		}))
		a := Registry(Config{Client: server.Client(), OpenAlexKey: "private-key"})["openalex"].(*adapter)
		a.endpoint = server.URL
		_, err := a.Fetch(t.Context(), Scope{Source: "openalex", Kind: "query"}, "")
		server.Close()
		var failure *SourceError
		if !errors.As(err, &failure) || failure.Retry != tt.retry || strings.Contains(err.Error(), "private") {
			t.Fatalf("HTTP %d 错误分类 %v", tt.status, err)
		}
		if tt.status == 429 && failure.After != time.Minute {
			t.Error("未保留来源要求的等待时间")
		}
		// The transport's connection error carries the request URL and its key.
		_, err = a.Fetch(t.Context(), Scope{Source: "openalex", Kind: "query"}, "")
		if err == nil || strings.Contains(err.Error(), "private-key") {
			t.Fatal("连接错误缺失或泄露了密钥")
		}
	}
}

func TestConferenceRecordWithoutDOIKeepsThePreprintSeparate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"paperId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"externalIds":{"ArXiv":"2501.01234v2","DBLP":"conf/acl/Example25"},"publicationTypes":["Conference"]}]}`)
	}))
	defer server.Close()
	a := Registry(Config{Client: server.Client()})["semanticscholar"].(*adapter)
	a.endpoint = server.URL
	p, err := a.Fetch(t.Context(), Scope{Source: "semanticscholar", Kind: "query"}, "")
	if err != nil || len(p.Records) != 1 {
		t.Fatal("未取得会议条目", err)
	}
	r := p.Records[0]
	preprint := Identifier{"arxiv", "2501.01234"}
	if slices.Contains(r.IDs, preprint) || !slices.Contains(r.Relations, Relation{"has_preprint", preprint}) || !slices.Contains(r.IDs, Identifier{"dblp", "conf/acl/Example25"}) {
		t.Fatalf("标识 %v，版本关系 %v", r.IDs, r.Relations)
	}
}
