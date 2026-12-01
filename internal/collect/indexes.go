package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

func crossref(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	dateFilter := "from-pub-date:" + s.From + ",until-pub-date:" + s.To
	if s.Mode == "incremental" {
		dateFilter = "from-index-date:" + s.From + ",until-index-date:" + s.To + ",from-pub-date:" + s.TopicSince
	}
	q := url.Values{"rows": {strconv.Itoa(pageSize)}, "cursor": {cursorOrStar(cursor)}}
	switch s.Kind {
	case "issn":
		dateFilter += ",issn:" + s.Selector
	case "query":
		q.Set("query.bibliographic", s.Selector)
	default:
		return Page{}, errFormat
	}
	q.Set("filter", dateFilter)
	if a.Contact != "" {
		q.Set("mailto", a.Contact)
	}
	var v struct {
		Message struct {
			Items []json.RawMessage
			Next  string `json:"next-cursor"`
		}
	}
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	if v.Message.Items == nil {
		return Page{}, errFormat
	}
	var page Page
	for _, raw := range v.Message.Items {
		var item struct {
			DOI, URL       string
			Title          []string
			Container      []string `json:"container-title"`
			Published      crossrefDate
			Online         crossrefDate `json:"published-online"`
			Print          crossrefDate `json:"published-print"`
			Posted         crossrefDate
			Type, Abstract string
			Author         []struct{ Given, Family, Name string }
			Relation       map[string][]struct {
				ID     string
				IDType string `json:"id-type"`
			}
		}
		if json.Unmarshal(raw, &item) != nil {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		r := Record{Key: doi(item.DOI), URL: item.URL, Bibliography: Bibliography{Title: first(item.Title), Venue: first(item.Container),
			Published: item.Published.value(), OnlineDate: item.Online.value(), PrintDate: item.Print.value(), Abstract: item.Abstract}}
		if r.Published == "" {
			r.Published = r.OnlineDate
			if r.Published == "" {
				r.Published = r.PrintDate
			}
		}
		if item.Type == "posted-content" {
			r.PreprintDate = item.Posted.value()
		}
		for _, author := range item.Author {
			name := strings.TrimSpace(author.Given + " " + author.Family)
			if name == "" {
				name = author.Name
			}
			if name != "" {
				r.Authors = append(r.Authors, name)
			}
		}
		r.publicationIDs(item.DOI, "")
		for _, rel := range []struct{ key, kind string }{{"is-preprint-of", "preprint_of"}, {"has-preprint", "has_preprint"}} {
			for _, target := range item.Relation[rel.key] {
				if strings.EqualFold(target.IDType, "doi") {
					r.relate(rel.kind, "doi", doi(target.ID))
				}
			}
		}
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	// Crossref also returns a cursor on the last (short) page.
	if len(v.Message.Items) >= pageSize {
		if v.Message.Next == "" {
			return Page{}, errFormat
		}
		page.Next = v.Message.Next
	}
	return page, nil
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

type crossrefDate struct {
	Parts [][]int `json:"date-parts"`
}

func (d crossrefDate) value() string {
	if len(d.Parts) == 0 || len(d.Parts[0]) == 0 {
		return ""
	}
	date := strconv.Itoa(d.Parts[0][0])
	for _, n := range d.Parts[0][1:] {
		date += fmt.Sprintf("-%02d", n)
	}
	return date
}

func openalex(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	filter := "from_publication_date:" + s.From + ",to_publication_date:" + s.To
	q := url.Values{"per_page": {strconv.Itoa(pageSize)}, "cursor": {cursorOrStar(cursor)}}
	switch s.Kind {
	case "issn":
		filter += ",locations.source.issn:" + s.Selector
	case "query":
		q.Set("search", s.Selector)
	default:
		return Page{}, errFormat
	}
	q.Set("filter", filter)
	if s.Mode == "incremental" && s.Basis == "updated" {
		filter = strings.Replace(filter, "from_publication_date:"+s.From+",to_publication_date:"+s.To, "from_updated_date:"+s.From+",to_updated_date:"+s.To+",from_publication_date:"+s.TopicSince, 1)
		q.Set("filter", filter)
	}
	if a.Contact != "" {
		q.Set("mailto", a.Contact)
	}
	if a.OpenAlexKey != "" {
		q.Set("api_key", a.OpenAlexKey)
	}
	var v struct {
		Meta *struct {
			Next string `json:"next_cursor"`
		}
		Results []json.RawMessage
	}
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	if v.Results == nil || v.Meta == nil {
		return Page{}, errFormat
	}
	page := Page{Next: v.Meta.Next}
	for _, raw := range v.Results {
		var item struct {
			ID, DOI, Title  string
			IDs             struct{ PMID, PMCID string }
			PublicationDate string           `json:"publication_date"`
			Abstract        map[string][]int `json:"abstract_inverted_index"`
			Authorships     []struct {
				Author struct {
					Name string `json:"display_name"`
				}
			}
			Type   string
			Topics []struct {
				Field struct {
					Name string `json:"display_name"`
				}
			}
			Primary struct {
				Source struct {
					Name string `json:"display_name"`
				}
			} `json:"primary_location"`
			Locations []struct {
				URL string `json:"landing_page_url"`
			}
		}
		if json.Unmarshal(raw, &item) != nil {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		key := strings.ToUpper(strings.TrimPrefix(item.ID, "https://openalex.org/"))
		if !openalexPattern.MatchString(key) {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		r := Record{Key: key, URL: "https://openalex.org/" + key, Bibliography: Bibliography{Title: item.Title, Venue: item.Primary.Source.Name,
			Published: datePart(item.PublicationDate), Abstract: alexAbstract(item.Abstract)}}
		for _, t := range item.Topics {
			if t.Field.Name != "" && !slices.Contains(r.Categories, t.Field.Name) {
				r.Categories = append(r.Categories, t.Field.Name)
			}
		}
		for _, a := range item.Authorships {
			if a.Author.Name != "" {
				r.Authors = append(r.Authors, a.Author.Name)
			}
		}
		if r.Published == "" {
			for _, layout := range []string{"2006-01", "2006"} {
				if _, err := time.Parse(layout, item.PublicationDate); err == nil {
					r.Published = item.PublicationDate
					break
				}
			}
		}
		if item.Type == "preprint" {
			r.PreprintDate = r.Published
		} else {
			r.OnlineDate = r.Published
		}
		r.identify("openalex", key)
		r.publicationIDs(item.DOI, "")
		r.biomedicalIDs(item.IDs.PMID, item.IDs.PMCID)
		for _, loc := range item.Locations {
			if strings.HasPrefix(loc.URL, "https://arxiv.org/abs/") || strings.HasPrefix(loc.URL, "http://arxiv.org/abs/") {
				id, _ := arxivID(loc.URL)
				if d := doi(item.DOI); item.Type != "preprint" && d != "" && !strings.HasPrefix(d, "10.48550/arxiv.") {
					r.relate("has_preprint", "arxiv", id)
				} else if item.Type == "preprint" && d == "" {
					r.identify("arxiv", id)
				}
			}
		}
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	return page, nil
}

func alexAbstract(index map[string][]int) string {
	type token struct {
		word string
		pos  int
	}
	var tokens []token
	for word, positions := range index {
		for _, pos := range positions {
			tokens = append(tokens, token{word, pos})
		}
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i].pos < tokens[j].pos })
	words := make([]string, len(tokens))
	for i, t := range tokens {
		words[i] = t.word
	}
	return strings.Join(words, " ")
}

func (r *Record) biomedicalIDs(rawPMID, rawPMCID string) {
	pmid := strings.TrimSuffix(strings.TrimPrefix(rawPMID, "https://pubmed.ncbi.nlm.nih.gov/"), "/")
	if pmidPattern.MatchString(pmid) {
		r.identify("pmid", pmid)
	}
	pmc := strings.TrimSuffix(rawPMCID, "/")
	if i := strings.LastIndexByte(pmc, '/'); i >= 0 {
		pmc = pmc[i+1:]
	}
	pmc = strings.ToUpper(pmc)
	n := strings.TrimPrefix(pmc, "PMC")
	if pmidPattern.MatchString(n) {
		r.identify("pmcid", "PMC"+n)
	}
}

func semanticScholar(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	if s.Kind != "query" {
		return Page{}, errFormat
	}
	q := url.Values{"query": {s.Selector}, "publicationDateOrYear": {s.From + ":" + s.To},
		"fields": {"paperId,title,authors,abstract,venue,publicationDate,year,externalIds,url,publicationTypes"}}
	if cursor != "" {
		q.Set("token", cursor)
	}
	var v struct {
		Data  []json.RawMessage
		Token string
	}
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	if v.Data == nil {
		return Page{}, errFormat
	}
	page := Page{Next: v.Token}
	for _, raw := range v.Data {
		var item struct {
			PaperID, Title, Venue, PublicationDate, URL string
			Year                                        int
			Abstract                                    string
			Authors                                     []struct{ Name string }
			ExternalIDs                                 struct{ DOI, ArXiv, PubMed, PubMedCentral, DBLP string }
			PublicationTypes                            []string
		}
		if json.Unmarshal(raw, &item) != nil {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		key := strings.ToLower(item.PaperID)
		if !s2Pattern.MatchString(key) {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		r := Record{Key: key, URL: item.URL, Bibliography: Bibliography{Title: item.Title, Venue: item.Venue, Published: datePart(item.PublicationDate), Abstract: item.Abstract}}
		for _, a := range item.Authors {
			if a.Name != "" {
				r.Authors = append(r.Authors, a.Name)
			}
		}
		if r.Published == "" && item.Year > 0 {
			r.Published = strconv.Itoa(item.Year)
		}
		r.identify("s2", key)
		isPublication := slices.Contains(item.PublicationTypes, "JournalArticle") || slices.Contains(item.PublicationTypes, "Conference") ||
			strings.HasPrefix(item.ExternalIDs.DBLP, "conf/") || item.ExternalIDs.PubMed != ""
		if isPublication && doi(item.ExternalIDs.DOI) == "" {
			// A conference record can have a DBLP key and an arXiv link but no DOI.
			id, _ := arxivID(item.ExternalIDs.ArXiv)
			r.relate("has_preprint", "arxiv", id)
		} else {
			r.publicationIDs(item.ExternalIDs.DOI, item.ExternalIDs.ArXiv)
		}
		r.biomedicalIDs(item.ExternalIDs.PubMed, item.ExternalIDs.PubMedCentral)
		if strings.HasPrefix(item.ExternalIDs.DBLP, "journals/corr/") && doi(item.ExternalIDs.DOI) != "" && !strings.HasPrefix(doi(item.ExternalIDs.DOI), "10.48550/arxiv.") {
			r.relate("has_preprint", "dblp", item.ExternalIDs.DBLP)
		} else {
			r.identify("dblp", item.ExternalIDs.DBLP)
		}
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	return page, nil
}
