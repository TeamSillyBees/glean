package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teamsillybees/glean/internal/collect"
)

var ErrNoText = errors.New("公开正文不可用")
var textClient = &http.Client{
	Timeout: 90 * time.Second,
	Transport: &http.Transport{
		DialContext:           publicDial,
		TLSHandshakeTimeout:   12 * time.Second,
		ResponseHeaderTimeout: 22 * time.Second,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || !validTextURL(r.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

func validTextURL(u *url.URL) bool {
	return u != nil && u.User == nil && u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") && u.Hostname() != ""
}
func publicDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrNoText
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("2002::/16").Contains(ip) || netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
			continue
		}
		conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
		err = e
	}
	if err == nil {
		err = ErrNoText
	}
	return nil, err
}
func retrieve(ctx context.Context, link string) ([]byte, error) {
	u, err := url.Parse(link)
	if err != nil || !validTextURL(u) {
		return nil, ErrNoText
	}
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil {
		return nil, ErrNoText
	}
	req.Header.Set("User-Agent", "Glean/0.1 (+https://github.com/TeamSillyBees/glean)")
	res, err := textClient.Do(req)
	if err != nil {
		return nil, errors.New("公开正文连接中断")
	}
	defer res.Body.Close()
	if res.StatusCode == 429 || res.StatusCode >= 500 {
		return nil, errors.New("公开正文服务暂不可用")
	}
	if res.StatusCode != 200 {
		return nil, ErrNoText
	}
	const limit = 18 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, errors.New("公开正文传输中断")
	}
	if len(data) > limit {
		return nil, ErrNoText
	}
	return data, nil
}

var sectionHeading = regexp.MustCompile(`(?im)^[\t ]*(?:(?:[0-9]+(?:\.[0-9]+)*|[IVXLCDM]+)[.)]?[\t ]+)?(?:materials and methods|methodology|methods?|approach|experiments?|experimental setup)[\t ]*[:.]?[\t ]*\r?$`)
var referencesHeading = regexp.MustCompile(`(?im)^[\t ]*(?:references|bibliography)[\t ]*\r?$`)

func articleText(ctx context.Context, b []byte) string {
	var out string
	if bytes.HasPrefix(b, []byte("%PDF-")) {
		extract, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(extract, "pdftotext", "-f", "1", "-l", "16", "-enc", "UTF-8", "-", "-")
		if cmd.Err != nil {
			python := "python3"
			if _, e := exec.LookPath(python); e != nil || runtime.GOOS == "windows" {
				python = "python"
			}
			const extractPDF = "from io import BytesIO\nfrom sys import stdin,stdout\nfrom pypdf import PdfReader\ndoc=PdfReader(BytesIO(stdin.buffer.read()))\nfor page in doc.pages[:16]:\n stdout.buffer.write(((page.extract_text() or '')[:60000]+'\\n').encode('utf-8'))"
			cmd = exec.CommandContext(extract, python, "-I", "-c", extractPDF)
		}
		cmd.Stdin = bytes.NewReader(b)
		v, err := cmd.Output()
		if err != nil {
			return ""
		}
		out = string(v)
	} else {
		dec := xml.NewDecoder(bytes.NewReader(b))
		dec.Strict = false
		dec.Entity = xml.HTMLEntity
		dec.AutoClose = xml.HTMLAutoClose
		var text strings.Builder
		depth := 0
		for {
			t, err := dec.Token()
			if err != nil {
				break
			}
			switch v := t.(type) {
			case xml.StartElement:
				switch v.Name.Local {
				case "h1", "h2", "h3", "h4", "h5", "h6", "title", "p", "br":
					text.WriteByte('\n')
				}
				if v.Name.Local == "article" {
					depth++
				}
				if v.Name.Local == "script" || v.Name.Local == "style" || v.Name.Local == "nav" {
					_ = dec.Skip()
				}
			case xml.EndElement:
				switch v.Name.Local {
				case "h1", "h2", "h3", "h4", "h5", "h6", "title", "p":
					text.WriteByte('\n')
				}
				if v.Name.Local == "article" {
					depth--
				}
			case xml.CharData:
				if depth > 0 {
					text.Write(v)
					text.WriteByte(' ')
				}
			}
		}
		out = text.String()
	}
	body := out
	if refs := referencesHeading.FindStringIndex(body); refs != nil {
		body = body[:refs[0]]
	}
	if loc := sectionHeading.FindStringIndex(body); loc != nil {
		section := strings.Join(strings.Fields(body[loc[0]:]), " ")
		if utf8.RuneCountInString(section) >= 800 {
			out = section
		}
	}
	runes := []rune(strings.Join(strings.Fields(out), " "))
	if len(runes) < 160 {
		return ""
	}
	return string(runes[:min(len(runes), 12000)])
}
func OpenText(ctx context.Context, w Work) (string, error) {
	// Leave time in the screening lease for the model call after checking alternate copies.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	links := w.OpenLinks
	if id := w.IDs["arxiv"]; id != "" {
		links = append(links, "https://arxiv.org/html/"+url.PathEscape(id), "https://arxiv.org/pdf/"+url.PathEscape(id))
	}
	if id := w.IDs["acl"]; id != "" {
		links = append(links, "https://aclanthology.org/"+url.PathEscape(id)+".pdf")
	}
	var temporary error
	try := func(link string, checkPMC bool) string {
		b, e := retrieve(ctx, link)
		if e != nil {
			if !errors.Is(e, ErrNoText) {
				temporary = e
			}
			return ""
		}
		if checkPMC && !licensedArticle(b) {
			return ""
		}
		return articleText(ctx, b)
	}
	if id := w.IDs["pmcid"]; id != "" {
		if t := try("https://www.ebi.ac.uk/europepmc/webservices/rest/"+url.PathEscape(id)+"/fullTextXML", true); t != "" {
			return t, nil
		}
	}
	for _, link := range links {
		if text := try(link, false); text != "" {
			return text, nil
		}
	}
	if doi, email := w.IDs["doi"], os.Getenv("GLEAN_CONTACT_EMAIL"); doi != "" && email != "" {
		b, e := retrieve(ctx, "https://api.unpaywall.org/v2/"+url.PathEscape(doi)+"?email="+url.QueryEscape(email))
		if e == nil {
			var r struct {
				Best *struct {
					PDF     string `json:"url_for_pdf"`
					License string `json:"license"`
				} `json:"best_oa_location"`
			}
			if json.Unmarshal(b, &r) == nil && r.Best != nil && r.Best.PDF != "" && collect.PublicLicense(r.Best.License) {
				if t := try(r.Best.PDF, false); t != "" {
					return t, nil
				}
			}
		} else if !errors.Is(e, ErrNoText) {
			temporary = e
		}
	}
	if temporary != nil {
		return "", temporary
	}
	return "", ErrNoText
}

// A PMCID identifies a record, not a reuse license. Read the article's own permissions.
func licensedArticle(b []byte) bool {
	var article struct {
		XMLName  xml.Name `xml:"article"`
		Licenses []struct {
			Href string `xml:"href,attr"`
			Ref  string `xml:"license_ref"`
		} `xml:"front>article-meta>permissions>license"`
	}
	if xml.Unmarshal(b, &article) != nil {
		return false
	}
	for _, l := range article.Licenses {
		if collect.PublicLicense(l.Href) || collect.PublicLicense(strings.TrimSpace(l.Ref)) {
			return true
		}
	}
	return false
}
