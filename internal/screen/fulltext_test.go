package screen

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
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
