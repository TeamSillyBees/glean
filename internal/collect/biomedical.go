package collect

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type pubmedDate struct {
	Year, Month, Day, MedlineDate string
	Type                          string `xml:"DateType,attr"`
}

func (d pubmedDate) value() string {
	year := d.Year
	if year == "" && len(d.MedlineDate) >= 4 {
		year = d.MedlineDate[:4]
	}
	if _, err := time.Parse("2006", year); err != nil {
		return ""
	}
	month, err := strconv.Atoi(d.Month)
	if err != nil {
		for _, layout := range []string{"Jan", "January"} {
			if m, e := time.Parse(layout, d.Month); e == nil {
				month = int(m.Month())
				break
			}
		}
	}
	if month < 1 || month > 12 {
		return year
	}
	ym := fmt.Sprintf("%s-%02d", year, month)
	day, err := strconv.Atoi(d.Day)
	if err == nil {
		full := fmt.Sprintf("%s-%02d", ym, day)
		if _, err = time.Parse(time.DateOnly, full); err == nil {
			return full
		}
	}
	return ym
}

func pubmed(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	offset, err := offsetValue(cursor)
	if err != nil {
		return Page{}, err
	}
	dateType := "pdat"
	term := s.Selector
	if s.Mode == "incremental" {
		dateType = "mdat"
		term += " AND (" + strings.ReplaceAll(s.TopicSince, "-", "/") + "[dp] : 3000[dp])"
	}
	q := url.Values{"db": {"pubmed"}, "term": {term}, "datetype": {dateType}, "mindate": {strings.ReplaceAll(s.From, "-", "/")}, "maxdate": {strings.ReplaceAll(s.To, "-", "/")}, "retmode": {"json"}, "retstart": {strconv.Itoa(offset)}, "retmax": {strconv.Itoa(pageSize)}}
	resp, err := a.get(ctx, a.endpoint+"/esearch.fcgi", q, s.Source)
	if err != nil {
		return Page{}, err
	}
	var search struct {
		Result *struct {
			Count string
			IDs   []string `json:"idlist"`
		} `json:"esearchresult"`
	}
	err = json.NewDecoder(resp.Body).Decode(&search)
	resp.Body.Close()
	if err != nil {
		return Page{}, decodeError(err)
	}
	if search.Result == nil || search.Result.IDs == nil {
		return Page{}, errFormat
	}
	total, err := strconv.Atoi(search.Result.Count)
	if err != nil {
		return Page{}, errFormat
	}
	if total > 9999 {
		return Page{}, &SourceError{Message: "PubMed 单次检索超过 9,999 条，请拆分日期范围"}
	}
	next, err := offsetNext(offset, len(search.Result.IDs), total)
	if err != nil {
		return Page{}, err
	}
	p := Page{Next: next, Scanned: len(search.Result.IDs)}
	if len(search.Result.IDs) == 0 {
		return p, nil
	}
	// NCBI counts both ESearch and EFetch toward its unauthenticated request rate.
	select {
	case <-ctx.Done():
		return Page{}, ctx.Err()
	case <-time.After(350 * time.Millisecond):
	}
	q = url.Values{"db": {"pubmed"}, "id": {strings.Join(search.Result.IDs, ",")}, "retmode": {"xml"}}
	resp, err = a.get(ctx, a.endpoint+"/efetch.fcgi", q, s.Source)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	var v struct {
		XMLName  xml.Name `xml:"PubmedArticleSet"`
		Articles []struct {
			Raw   string  `xml:",innerxml"`
			PMID  string  `xml:"MedlineCitation>PMID"`
			Title xmlText `xml:"MedlineCitation>Article>ArticleTitle"`
			Venue string  `xml:"MedlineCitation>Article>Journal>Title"`
			Issue struct {
				Medium string     `xml:"CitedMedium,attr"`
				Date   pubmedDate `xml:"PubDate"`
			} `xml:"MedlineCitation>Article>Journal>JournalIssue"`
			Dates    []pubmedDate `xml:"MedlineCitation>Article>ArticleDate"`
			Abstract []xmlText    `xml:"MedlineCitation>Article>Abstract>AbstractText"`
			Authors  []struct {
				First string `xml:"ForeName"`
				Last  string `xml:"LastName"`
				Group string `xml:"CollectiveName"`
			} `xml:"MedlineCitation>Article>AuthorList>Author"`
			IDs []struct {
				Type  string `xml:"IdType,attr"`
				Value string `xml:",chardata"`
			} `xml:"PubmedData>ArticleIdList>ArticleId"`
		} `xml:"PubmedArticle"`
	}
	if err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&v); err != nil {
		return Page{}, decodeError(err)
	}
	seen := map[string]bool{}
	for _, x := range v.Articles {
		raw, _ := json.Marshal(map[string]string{"xml": x.Raw})
		seen[x.PMID] = true
		r := Record{Key: x.PMID, URL: "https://pubmed.ncbi.nlm.nih.gov/" + x.PMID + "/", Bibliography: Bibliography{Title: string(x.Title), Venue: x.Venue, Published: x.Issue.Date.value()}}
		switch x.Issue.Medium {
		case "Print":
			r.PrintDate = r.Published
		case "Internet":
			r.OnlineDate = r.Published
		}
		for _, d := range x.Dates {
			if date := d.value(); d.Type == "Electronic" && date != "" {
				r.OnlineDate = date
				if r.Published == "" || (x.Issue.Medium == "Internet" && strings.HasPrefix(date, r.Published)) {
					r.Published = date
				}
				break
			}
		}
		for _, v := range x.Abstract {
			r.Abstract += string(v) + " "
		}
		r.Abstract = strings.TrimSpace(r.Abstract)
		for _, v := range x.Authors {
			name := strings.TrimSpace(v.First + " " + v.Last)
			if name == "" {
				name = strings.TrimSpace(v.Group)
			}
			if name != "" {
				r.Authors = append(r.Authors, name)
			}
		}
		r.biomedicalIDs(x.PMID, "")
		for _, v := range x.IDs {
			switch v.Type {
			case "doi":
				r.publicationIDs(v.Value, "")
			case "pmc":
				r.biomedicalIDs("", v.Value)
			}
		}
		if err = p.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	for _, id := range search.Result.IDs {
		if !seen[id] {
			raw, _ := json.Marshal(id)
			p.reject(raw, "EFetch 未返回该 PMID 的文章记录")
		}
	}
	return p, nil
}

func europePMC(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	date := "FIRST_PDATE:[" + s.From + " TO " + s.To + "]"
	if s.Mode == "incremental" {
		date = "UPDATE_DATE:[" + s.From + " TO " + s.To + "] AND FIRST_PDATE:[" + s.TopicSince + " TO 9999-12-31]"
	}
	q := url.Values{"query": {"(" + s.Selector + ") AND " + date}, "resultType": {"core"}, "format": {"json"}, "pageSize": {strconv.Itoa(pageSize)}, "cursorMark": {cursorOrStar(cursor)}}
	var v struct {
		Next       string `json:"nextCursorMark"`
		ResultList struct{ Result []json.RawMessage }
	}
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	if v.ResultList.Result == nil {
		return Page{}, errFormat
	}
	var p Page
	for _, raw := range v.ResultList.Result {
		var x struct {
			ID, Source, Title, DOI, PMID, PMCID, AbstractText, FirstPublicationDate, License string
			JournalInfo                                                                      struct{ Journal struct{ Title string } }
			AuthorList                                                                       struct{ Author []struct{ FullName string } }
		}
		if json.Unmarshal(raw, &x) != nil || x.ID == "" || x.Source == "" {
			p.reject(raw, "Europe PMC 记录缺少标识")
			continue
		}
		r := Record{Key: x.Source + "/" + x.ID, URL: "https://europepmc.org/article/" + url.PathEscape(x.Source) + "/" + url.PathEscape(x.ID), Bibliography: Bibliography{Title: x.Title, Venue: x.JournalInfo.Journal.Title, Abstract: x.AbstractText, Published: x.FirstPublicationDate, License: x.License}}
		r.identify("epmc", r.Key)
		r.publicationIDs(x.DOI, "")
		r.biomedicalIDs(x.PMID, x.PMCID)
		for _, a := range x.AuthorList.Author {
			r.Authors = append(r.Authors, a.FullName)
		}
		if err := p.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	if len(v.ResultList.Result) >= pageSize {
		if v.Next == "" || v.Next == cursor {
			return Page{}, errFormat
		}
		p.Next = v.Next
	}
	return p, nil
}

func unpaywall(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	if a.Contact == "" {
		return Page{}, &SourceError{Message: "Unpaywall 需要 GLEAN_CONTACT_EMAIL"}
	}
	id := doi(s.Selector)
	if s.Kind != "doi" || id == "" || cursor != "" {
		return Page{}, errFormat
	}
	resp, err := a.get(ctx, a.endpoint+"/"+url.PathEscape(id), url.Values{"email": {a.Contact}}, s.Source)
	if err != nil {
		if up, ok := err.(*SourceError); ok && up.Status == http.StatusNotFound {
			return Page{}, nil
		}
		return Page{}, err
	}
	defer resp.Body.Close()
	var raw json.RawMessage
	if err = json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return Page{}, decodeError(err)
	}
	var x struct {
		DOI, Title string
		Best       *struct {
			URL, License string
			PDF          string `json:"url_for_pdf"`
		} `json:"best_oa_location"`
	}
	if json.Unmarshal(raw, &x) != nil || doi(x.DOI) != id {
		return Page{}, errFormat
	}
	r := Record{Key: id, URL: "https://doi.org/" + id, Bibliography: Bibliography{Title: x.Title}}
	r.identify("doi", id)
	if x.Best != nil {
		r.OpenURL = x.Best.PDF
		if r.OpenURL == "" {
			r.OpenURL = x.Best.URL
		}
		r.License = x.Best.License
	}
	var page Page
	err = page.add(r, raw)
	return page, err
}
