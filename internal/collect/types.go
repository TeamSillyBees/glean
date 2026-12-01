// Package collect translates one public source page into observations and its continuation.
package collect

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
)

type Scope struct {
	Source, Kind, Selector, Mode string
	Basis                        string // updated, published, or edition
	From, To, TopicSince         string // Inclusive ISO dates; volume selectors identify a whole edition.
}

type Identifier struct{ Type, Value string }
type Relation struct {
	Kind   string
	Target Identifier
}

type Record struct {
	Bibliography
	Key, URL, Version string
	IDs               []Identifier
	Relations         []Relation
	Raw               json.RawMessage
}

// Bibliography retains date precision (year, month or day) and distinguishes types of publication.
type Bibliography struct {
	OpenURL      string   `json:"open_url,omitempty"`
	Track        string   `json:"track,omitempty"`
	License      string   `json:"license,omitempty"`
	Categories   []string `json:"categories,omitempty"`
	Title        string   `json:"title,omitempty"`
	Venue        string   `json:"venue,omitempty"`
	Published    string   `json:"published,omitempty"`
	Authors      []string `json:"authors,omitempty"`
	Abstract     string   `json:"abstract,omitempty"`
	PreprintDate string   `json:"preprint_date,omitempty"`
	OnlineDate   string   `json:"online_date,omitempty"`
	PrintDate    string   `json:"print_date,omitempty"`
}

type Page struct {
	AdvancedRange bool // An empty PubMed subrange can still advance the saved search.
	Records       []Record
	Rejected      []Rejected
	Scanned       int
	Next          string
}

type Rejected struct {
	Raw    json.RawMessage
	Reason string
}

func (p *Page) reject(raw json.RawMessage, reason string) {
	p.Rejected = append(p.Rejected, Rejected{raw, reason})
}

type Source interface {
	Fetch(context.Context, Scope, string) (Page, error)
}

var (
	doiPattern      = regexp.MustCompile(`^10\.[0-9]{4,9}/[^\s]+$`)
	arxivPattern    = regexp.MustCompile(`^([0-9]{4}\.[0-9]{4,5}|[a-z][a-z0-9.-]*/[0-9]{7})(v[1-9][0-9]*)?$`)
	openalexPattern = regexp.MustCompile(`^W[0-9]+$`)
	s2Pattern       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	pmidPattern     = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func doi(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range []string{"https://doi.org/", "http://doi.org/", "http://dx.doi.org/", "https://dx.doi.org/", "doi:"} {
		v = strings.TrimSpace(strings.TrimPrefix(v, prefix))
	}
	if doiPattern.MatchString(v) {
		return v
	}
	return ""
}

func arxivID(value string) (string, string) {
	v := strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range []string{"https://arxiv.org/abs/", "http://arxiv.org/abs/", "arxiv:", "10.48550/arxiv."} {
		v = strings.TrimPrefix(v, prefix)
	}
	parts := arxivPattern.FindStringSubmatch(v)
	if parts == nil {
		return "", ""
	}
	return parts[1], parts[2]
}

func (r *Record) identify(kind, value string) {
	if value == "" {
		return
	}
	id := Identifier{kind, value}
	for _, known := range r.IDs {
		if known == id {
			return
		}
	}
	r.IDs = append(r.IDs, id)
}

func (r *Record) relate(kind, idType, value string) {
	if value != "" {
		r.Relations = append(r.Relations, Relation{kind, Identifier{idType, value}})
	}
}

// Aggregators often attach an arXiv ID to the journal version. Keep its own identity separate.
func (r *Record) publicationIDs(rawDOI, rawArxiv string) {
	d := doi(rawDOI)
	a, version := arxivID(rawArxiv)
	preprint, _ := arxivID(d)
	r.identify("doi", d)
	switch {
	case preprint != "":
		r.identify("arxiv", preprint)
	case d != "" && a != "":
		r.relate("has_preprint", "arxiv", a)
	case a != "":
		r.identify("arxiv", a)
		r.Version = version
	}
}
