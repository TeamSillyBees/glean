package screen

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestArticleSectionsExcludeLandingPage(t *testing.T) {
	text := strings.Repeat("Details of the proposed extraction method and evaluation. ", 8)
	t1 := articleText(t.Context(), []byte("<article><body><sec><title>Methods</title><p>"+text+"</p></sec></body></article>"))
	if !strings.Contains(t1, "proposed extraction") {
		t.Fatal("缺少方法段")
	}
	if articleText(t.Context(), []byte("<html><body><main>"+text+"</main></body></html>")) != "" {
		t.Fatal("把落地页当成论文正文")
	}
}

func TestArticleStartsAtACompleteSection(t *testing.T) {
	intro := "<p>İstanbul 的摘要 compares methods for extraction. " + strings.Repeat("研究简介。", 50) + "</p>"
	body := strings.Repeat("实验方法与结果。", 1800)
	read := func(content string) string { return articleText(t.Context(), []byte("<article>"+content+"</article>")) }
	got := read(intro + "<h2>II. Experiments</h2><p>" + body + "</p><h3>Methods</h3><p>" + body + "</p>")
	if !strings.HasPrefix(got, "II. Experiments 实验") || !utf8.ValidString(got) || utf8.RuneCountInString(got) != 12000 {
		t.Fatal("应从最早的章节标题截取完整字符")
	}
	for _, tail := range []string{"<p>Methods appear in the references.</p>", "<h2>Methods</h2><p>短段</p>", "<h2>References</h2><h3>Methods</h3><p>" + body + "</p>"} {
		if got := read(intro + tail); !strings.HasPrefix(got, "İstanbul 的摘要") {
			t.Fatal("摘要里的裸词或文末短段导致正文开头被丢弃")
		}
	}
}
func TestArticleReuseLicense(t *testing.T) {
	for _, tc := range []struct {
		permissions string
		want        bool
	}{
		{`<license xlink:href="https://creativecommons.org/licenses/by/4.0/"/>`, true},
		{`<license><ali:license_ref>https://creativecommons.org/licenses/by-sa/4.0/</ali:license_ref></license>`, true},
		{`<license xlink:href="https://creativecommons.org/licenses/by-nc-nd/4.0/"/>`, false},
		{"", false},
	} {
		xml := `<article xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:ali="http://www.niso.org/schemas/ali/1.0/"><front><article-meta><permissions>` +
			tc.permissions + `</permissions></article-meta></front><body><p>https://creativecommons.org/licenses/by/4.0/</p></body></article>`
		if got := licensedArticle([]byte(xml)); got != tc.want {
			t.Errorf("论文许可 %q = %v，期望 %v", tc.permissions, got, tc.want)
		}
	}
}

func TestOpenACLFulltext(t *testing.T) {
	id := os.Getenv("GLEAN_TEST_ACL_FULLTEXT")
	if id == "" {
		t.Skip("按需设置公开 ACL 论文 ID，联网验证 PDF 提取")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	text, err := OpenText(ctx, Work{IDs: map[string]string{"acl": id}})
	if err != nil || len([]rune(text)) < 160 {
		t.Fatalf("未取到可读公开正文 %v", err)
	}
	t.Logf("提取 %d 个字符供复判", len([]rune(text)))
}
