package collect

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// XML titles can contain inline markup such as ACL's fixed-case elements.
type xmlText string

func (v *xmlText) UnmarshalXML(dec *xml.Decoder, start xml.StartElement) error {
	var b strings.Builder
	for depth := 1; depth > 0; {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			b.Write(t)
		}
	}
	*v = xmlText(strings.Join(strings.Fields(b.String()), " "))
	return nil
}

var volumePattern = regexp.MustCompile(`^([0-9]{4}\.[a-z0-9]+)-([a-z0-9]+)$`)

func acl(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	parts := volumePattern.FindStringSubmatch(s.Selector)
	if s.Kind != "volume" || parts == nil || cursor != "" {
		return Page{}, errFormat
	}
	resp, err := a.get(ctx, a.endpoint+"/"+parts[1]+".xml", nil, s.Source)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	dec := xml.NewDecoder(resp.Body)
	var page Page
	var inCollection, selected bool
	var published, metaXML string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return Page{}, notPublished()
		}
		if err != nil {
			return Page{}, decodeError(err)
		}
		if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "volume" && selected {
			return page, nil
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "collection":
			inCollection = xmlAttr(start, "id") == parts[1]
		case "volume":
			selected = inCollection && xmlAttr(start, "id") == parts[2]
			if !selected {
				if err := dec.Skip(); err != nil {
					return Page{}, decodeError(err)
				}
			}
		case "meta":
			if !selected {
				continue
			}
			var meta struct {
				Inner string `xml:",innerxml"`
				Year  string `xml:"year"`
				Month string `xml:"month"`
			}
			if err := dec.DecodeElement(&meta, &start); err != nil {
				return Page{}, decodeError(err)
			}
			metaXML = meta.Inner
			published = meta.Year
			if t, err := time.Parse("January", meta.Month); err == nil {
				published += "-" + t.Format("01")
			}
		case "paper":
			if !selected {
				continue
			}
			var item struct {
				Inner    string  `xml:",innerxml"`
				ID       string  `xml:"id,attr"`
				Title    xmlText `xml:"title"`
				DOI      string  `xml:"doi"`
				Abstract xmlText `xml:"abstract"`
				Authors  []struct {
					First string `xml:"first"`
					Last  string `xml:"last"`
				} `xml:"author"`
			}
			if err := dec.DecodeElement(&item, &start); err != nil {
				return Page{}, decodeError(err)
			}
			if item.ID == "" {
				raw, _ := json.Marshal(item.Inner)
				page.reject(raw, "ACL 条目缺少编号")
				continue
			}
			key := s.Selector + "." + item.ID
			r := Record{Key: key, URL: "https://aclanthology.org/" + key + "/", Bibliography: Bibliography{Title: string(item.Title),
				Venue: aclVenue(parts[1], parts[2]), Track: parts[2], Published: published, OnlineDate: published, Abstract: string(item.Abstract)}}
			for _, author := range item.Authors {
				if name := strings.TrimSpace(author.First + " " + author.Last); name != "" {
					r.Authors = append(r.Authors, name)
				}
			}
			if strings.HasSuffix(parts[1], ".findings") {
				r.Track = "Findings"
			}
			if venue := r.Venue; parts[1][:4] >= "2016" && (venue == "ACL" || venue == "EMNLP" || venue == "EACL") {
				r.License = "https://creativecommons.org/licenses/by/4.0/"
			}
			r.identify("acl", key)
			r.publicationIDs(item.DOI, "")
			raw, _ := json.Marshal(map[string]string{"id": key, "paper_xml": item.Inner, "volume_meta_xml": metaXML})
			if err := page.add(r, raw); err != nil {
				return Page{}, err
			}
		}
	}
}

func aclVenue(collection, track string) string {
	_, venue, _ := strings.Cut(collection, ".")
	if venue == "findings" {
		venue = track
	}
	return strings.ToUpper(venue)
}

func xmlAttr(start xml.StartElement, key string) string {
	for _, a := range start.Attr {
		if a.Name.Local == key {
			return a.Value
		}
	}
	return ""
}

func arxiv(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	if s.Kind == "oai" {
		return arxivUpdates(ctx, a, s, cursor)
	}
	if s.Kind != "query" {
		return Page{}, errFormat
	}
	offset, err := offsetValue(cursor)
	if err != nil {
		return Page{}, err
	}
	dates := strings.ReplaceAll(s.From, "-", "") + "0000 TO " + strings.ReplaceAll(s.To, "-", "") + "2359"
	q := url.Values{"search_query": {"(" + s.Selector + ") AND submittedDate:[" + dates + "]"},
		"start": {strconv.Itoa(offset)}, "max_results": {strconv.Itoa(pageSize)}, "sortBy": {"submittedDate"}, "sortOrder": {"ascending"}}
	if s.Mode == "incremental" {
		// Atom supports sorting by lastUpdatedDate, but its search grammar only offers submittedDate.
		// Older preprints can acquire a qualifying revision or publication DOI in this window.
		q.Set("search_query", s.Selector)
		q.Set("sortBy", "lastUpdatedDate")
		q.Set("sortOrder", "descending")
	}
	resp, err := a.get(ctx, a.endpoint, q, s.Source)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Total   *int     `xml:"totalResults"`
		Start   *int     `xml:"startIndex"`
		Entries []struct {
			Inner      string `xml:",innerxml"`
			ID         string `xml:"id"`
			Updated    string `xml:"updated"`
			Categories []struct {
				Term string `xml:"term,attr"`
			} `xml:"category"`
			License   string   `xml:"license"`
			Title     xmlText  `xml:"title"`
			Published string   `xml:"published"`
			DOI       string   `xml:"doi"`
			Abstract  xmlText  `xml:"summary"`
			Authors   []string `xml:"author>name"`
		} `xml:"entry"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&feed); err != nil {
		return Page{}, decodeError(err)
	}
	if feed.Total == nil || feed.Start == nil || *feed.Start != offset {
		return Page{}, errFormat
	}
	next, err := offsetNext(offset, len(feed.Entries), *feed.Total)
	if err != nil {
		return Page{}, err
	}
	page := Page{Next: next, Scanned: len(feed.Entries)}
	for _, item := range feed.Entries {
		if s.Mode == "incremental" {
			date := datePart(item.Updated)
			if date == "" {
				raw, _ := json.Marshal(item.Inner)
				page.reject(raw, "缺少修订日期")
				continue
			}
			if date < s.From {
				page.Next = ""
				break
			}
			if date > s.To {
				continue
			}
		}
		id, version := arxivID(item.ID)
		r := Record{Key: id, URL: "https://arxiv.org/abs/" + id, Version: version, Bibliography: Bibliography{Title: string(item.Title),
			Venue: "arXiv", Published: datePart(item.Published), PreprintDate: datePart(item.Published), Abstract: string(item.Abstract), Authors: item.Authors}}
		// The arXiv API terms include abstracts in CC0 descriptive metadata.
		r.License = "https://creativecommons.org/publicdomain/zero/1.0/"
		for _, cat := range item.Categories {
			r.Categories = append(r.Categories, cat.Term)
		}
		r.identify("arxiv", id)
		if d := doi(item.DOI); d != "" {
			if other, _ := arxivID(d); other == id {
				r.identify("doi", d)
			} else {
				r.relate("preprint_of", "doi", d)
			}
		}
		raw, _ := json.Marshal(map[string]string{"entry_xml": item.Inner})
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	return page, nil
}
