package collect

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var publicLicense = regexp.MustCompile(`^(cc0|cc[ -]by([ -]sa)?)([ -][0-9.]+)?$|^https?://creativecommons[.]org/(licenses/by(-sa)?|publicdomain/zero)/[0-9.]+/?$`)

// PublicLicense accepts the same reuse terms as glean_public_license in PostgreSQL.
func PublicLicense(license string) bool {
	return publicLicense.MatchString(strings.ToLower(license))
}

func rxiv(ctx context.Context, a *adapter, s Scope, cursor string) (Page, error) {
	offset, err := offsetValue(cursor)
	if err != nil || s.Kind != "feed" || s.Selector != "*" || datePart(s.From) != s.From || s.From == "" || datePart(s.To) != s.To || s.To < s.From {
		return Page{}, errFormat
	}
	endpoint := a.endpoint + "/" + s.Source + "/" + s.From + "/" + s.To + "/" + strconv.Itoa(offset) + "/json"
	var result struct {
		Messages []struct {
			Status               string
			Cursor, Count, Total json.Number
		}
		Collection []json.RawMessage
	}
	pageAPI := *a
	pageAPI.endpoint = endpoint
	if err := pageAPI.json(ctx, s, nil, &result); err != nil {
		return Page{}, err
	}
	if len(result.Messages) != 1 || result.Collection == nil {
		return Page{}, errFormat
	}
	m := result.Messages[0]
	if m.Status == "no posts found" && offset == 0 && len(result.Collection) == 0 {
		return Page{}, nil
	}
	start, startErr := strconv.Atoi(m.Cursor.String())
	count, countErr := strconv.Atoi(m.Count.String())
	total, totalErr := strconv.Atoi(m.Total.String())
	if m.Status != "ok" || startErr != nil || start != offset || countErr != nil || count != len(result.Collection) || totalErr != nil || total < start+count {
		return Page{}, errFormat
	}
	next, err := offsetNext(start, count, total)
	if err != nil {
		return Page{}, err
	}
	p := Page{Next: next}
	for _, raw := range result.Collection {
		var x struct {
			DOI, Title, Authors, Date, License, Category, JatsXML, Abstract, Published, Server string
			Version                                                                            json.Number
		}
		if json.Unmarshal(raw, &x) != nil || doi(x.DOI) == "" || !strings.EqualFold(x.Server, s.Source) || x.Date < s.From || x.Date > s.To || datePart(x.Date) != x.Date {
			p.reject(raw, "预印本记录缺少有效 DOI、平台或公开日期")
			continue
		}
		version, err := strconv.Atoi(x.Version.String())
		if err != nil || version < 1 {
			p.reject(raw, "预印本版本号无效")
			continue
		}
		id := doi(x.DOI)
		r := Record{Key: id, URL: "https://doi.org/" + id, Version: "v" + strconv.Itoa(version),
			Bibliography: Bibliography{Title: x.Title, Venue: x.Server, Published: x.Date, PreprintDate: x.Date,
				Abstract: x.Abstract, License: strings.ReplaceAll(strings.ToLower(x.License), "_", "-")}}
		if r.License == "cc-zero" {
			r.License = "cc0"
		}
		for _, author := range strings.Split(x.Authors, ";") {
			if name := strings.TrimSpace(author); name != "" {
				r.Authors = append(r.Authors, name)
			}
		}
		if x.Category != "" {
			r.Categories = []string{x.Category}
		}
		u, err := url.Parse(x.JatsXML)
		if PublicLicense(r.License) && err == nil && u.Scheme == "https" && u.User == nil && u.Host == "www."+s.Source+".org" && strings.HasPrefix(u.Path, "/content/") && strings.HasSuffix(u.Path, ".xml") {
			r.OpenURL = u.String()
		}
		r.identify("doi", id)
		if published := doi(x.Published); published != id {
			r.relate("preprint_of", "doi", published)
		}
		if err := p.add(r, raw); err != nil {
			return Page{}, err
		}
	}
	return p, nil
}
