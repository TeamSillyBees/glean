package collect

import (
	"context"
	"encoding/json"
	"html"
	"net/url"
	"strconv"
	"time"
)

func dblp(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	if s.Kind != "volume" {
		return Page{}, errFormat
	}
	offset, err := offsetValue(cursor)
	if err != nil {
		return Page{}, err
	}
	q := url.Values{"q": {"toc:" + s.Selector + ":"}, "format": {"json"}, "h": {strconv.Itoa(pageSize)}, "f": {strconv.Itoa(offset)}}
	var v struct {
		Result struct {
			Status struct {
				Code string `json:"@code"`
			}
			Hits struct {
				Total string `json:"@total"`
				First string `json:"@first"`
				Hit   []json.RawMessage
			}
		}
	}
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	total, err := strconv.Atoi(v.Result.Hits.Total)
	if err != nil || v.Result.Status.Code != "200" {
		return Page{}, errFormat
	}
	if len(v.Result.Hits.Hit) > 0 && v.Result.Hits.First != strconv.Itoa(offset) {
		return Page{}, errFormat
	}
	if total == 0 && offset == 0 {
		return Page{}, notPublished()
	}
	next, err := offsetNext(offset, len(v.Result.Hits.Hit), total)
	if err != nil {
		return Page{}, err
	}
	page := Page{Next: next}
	for _, raw := range v.Result.Hits.Hit {
		var h struct {
			Info struct {
				Key, Title, DOI, URL, Venue, Year string
				Authors                           struct{ Author json.RawMessage }
			}
		}
		if json.Unmarshal(raw, &h) != nil {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		v := h.Info
		r := Record{Key: v.Key, URL: v.URL, Bibliography: Bibliography{Title: html.UnescapeString(v.Title), Venue: v.Venue, Published: v.Year, Authors: dblpAuthors(v.Authors.Author)}}
		r.identify("dblp", v.Key)
		r.publicationIDs(v.DOI, "")
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	return page, nil
}

// DBLP encodes a single author as one object and coauthors as an array.
func dblpAuthors(raw json.RawMessage) []string {
	type author struct{ Text string }
	var people []author
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '[' {
		if json.Unmarshal(raw, &people) != nil {
			return nil
		}
	} else {
		var p author
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		people = []author{p}
	}
	var names []string
	for _, p := range people {
		if p.Text != "" {
			names = append(names, html.UnescapeString(p.Text))
		}
	}
	return names
}

func openreview(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	if s.Kind != "volume" {
		return Page{}, errFormat
	}
	offset, err := offsetValue(cursor)
	if err != nil {
		return Page{}, err
	}
	q := url.Values{"content.venueid": {s.Selector}, "limit": {strconv.Itoa(pageSize)}, "sort": {"number:asc"}, "offset": {strconv.Itoa(offset)}}
	var v struct{ Notes []json.RawMessage }
	if err := a.json(ctx, s, q, &v); err != nil {
		return Page{}, err
	}
	if v.Notes == nil {
		return Page{}, errFormat
	}
	if offset == 0 && len(v.Notes) == 0 {
		return Page{}, notPublished()
	}
	var page Page
	for _, raw := range v.Notes {
		var note struct {
			ID      string
			PDate   int64
			License string
			Content struct {
				Title, Venue, VenueID, DOI, Abstract struct{ Value string }
				Authors                              struct{ Value []string }
			}
		}
		if json.Unmarshal(raw, &note) != nil || note.Content.VenueID.Value != s.Selector {
			page.reject(raw, "来源记录字段或标识无效")
			continue
		}
		r := Record{Key: note.ID, Bibliography: Bibliography{Title: note.Content.Title.Value, Venue: note.Content.Venue.Value,
			Abstract: note.Content.Abstract.Value, Authors: note.Content.Authors.Value},
			URL: "https://openreview.net/forum?id=" + url.QueryEscape(note.ID)}
		if note.PDate > 0 {
			r.Published = time.UnixMilli(note.PDate).UTC().Format(time.DateOnly)
			r.OnlineDate = r.Published
		}
		r.License = note.License
		r.Track = note.Content.Venue.Value
		r.identify("openreview", note.ID)
		r.publicationIDs(note.Content.DOI.Value, "")
		if err := page.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	if len(v.Notes) == pageSize {
		page.Next = strconv.Itoa(offset + len(v.Notes))
	}
	return page, nil
}
