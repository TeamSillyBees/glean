package collect

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/url"
	"strings"
)

// OAI datestamps also cover bibliographic edits that need not create a new arXiv version.
func arxivUpdates(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	q := url.Values{"verb": {"ListRecords"}}
	if cursor != "" {
		q.Set("resumptionToken", cursor)
	} else {
		q.Set("metadataPrefix", "arXiv")
		q.Set("from", s.From)
		q.Set("until", s.To)
	}
	resp, err := a.get(ctx, "https://oaipmh.arxiv.org/oai", q, s.Source)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	type item struct {
		Raw        string  `xml:",innerxml"`
		ID         string  `xml:"id"`
		Created    string  `xml:"created"`
		Title      xmlText `xml:"title"`
		Abstract   xmlText `xml:"abstract"`
		DOI        string  `xml:"doi"`
		Categories string  `xml:"categories"`
		Authors    []struct {
			First string `xml:"forenames"`
			Last  string `xml:"keyname"`
		} `xml:"authors>author"`
	}
	var doc struct {
		XMLName xml.Name `xml:"OAI-PMH"`
		Error   *struct {
			Code string `xml:"code,attr"`
		} `xml:"error"`
		List *struct {
			Next    string `xml:"resumptionToken"`
			Records []struct {
				Header struct {
					Status string `xml:"status,attr"`
					Stamp  string `xml:"datestamp"`
				} `xml:"header"`
				Meta item `xml:"metadata>arXiv"`
			} `xml:"record"`
		} `xml:"ListRecords"`
	}
	if err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&doc); err != nil {
		return Page{}, decodeError(err)
	}
	if doc.Error != nil {
		if doc.Error.Code == "noRecordsMatch" {
			return Page{}, nil
		}
		return Page{}, errFormat
	}
	if doc.List == nil {
		return Page{}, errFormat
	}
	p := Page{Next: strings.TrimSpace(doc.List.Next), Scanned: len(doc.List.Records)}
	for _, entry := range doc.List.Records {
		if entry.Header.Status == "deleted" {
			continue
		}
		v := entry.Meta
		id, _ := arxivID(v.ID)
		raw, _ := json.Marshal(map[string]string{"oai_datestamp": entry.Header.Stamp, "metadata_xml": v.Raw})
		record := Record{Key: id, URL: "https://arxiv.org/abs/" + id, Bibliography: Bibliography{Title: string(v.Title), Abstract: string(v.Abstract), Venue: "arXiv", Published: v.Created, PreprintDate: v.Created, Categories: strings.Fields(v.Categories), License: "https://creativecommons.org/publicdomain/zero/1.0/"}}
		for _, author := range v.Authors {
			if name := strings.TrimSpace(author.First + " " + author.Last); name != "" {
				record.Authors = append(record.Authors, name)
			}
		}
		record.identify("arxiv", id)
		if d := doi(v.DOI); d != "" {
			if pre, _ := arxivID(d); pre == id {
				record.identify("doi", d)
			} else {
				record.relate("preprint_of", "doi", d)
			}
		}
		if err = p.add(record, raw); err != nil {
			return Page{}, err
		}
	}
	return p, nil
}
