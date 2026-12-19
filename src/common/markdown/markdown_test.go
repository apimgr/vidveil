// SPDX-License-Identifier: MIT
package markdown

import (
	"strings"
	"testing"
)

func TestToDocumentHTMLRelevelsHeadingsRelativeToShallowest(t *testing.T) {
	got := string(ToDocumentHTML("# Main\n\n## Section\n\n#### Detail\n\n###### Capped"))
	for _, heading := range []string{"<h3>Main</h3>", "<h4>Section</h4>", "<h5>Detail</h5>", "<h6>Capped</h6>"} {
		if !strings.Contains(got, heading) {
			t.Errorf("rendered document %q does not contain %q", got, heading)
		}
	}
}

func TestToDocumentHTMLStartsAtH3AndDoesNotSkipLevels(t *testing.T) {
	got := string(ToDocumentHTML("## Section\n\n##### Detail"))
	for _, heading := range []string{"<h3>Section</h3>", "<h4>Detail</h4>"} {
		if !strings.Contains(got, heading) {
			t.Errorf("rendered document %q does not contain %q", got, heading)
		}
	}
}

func TestToHTMLDoesNotInterpretHeadings(t *testing.T) {
	got := string(ToHTML("# Plain text"))
	if strings.Contains(got, "<h") {
		t.Fatalf("ToHTML interpreted an operator heading: %q", got)
	}
}

func TestToDocumentHTMLUsesCommonMarkAndSanitizes(t *testing.T) {
	source := "# Main\n\n> **Quoted text**\n\n| Name | Value |\n| --- | --- |\n| app | safe |\n\n```text\n<script>alert(1)</script>\n```\n\n[external](https://example.com/policy)"
	got := string(ToDocumentHTML(source))
	for _, want := range []string{
		"<h3>Main</h3>",
		"<blockquote>",
		"<strong>Quoted text</strong>",
		"<table>",
		"<td>app</td>",
		"<pre><code",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		`rel="noopener noreferrer nofollow ugc"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered CommonMark %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "<script>") {
		t.Fatalf("raw HTML passed through Markdown renderer: %q", got)
	}
}

func TestToHTMLUsesCommonMarkFormatting(t *testing.T) {
	got := string(ToHTML("**bold** and *emphasized*"))
	if !strings.Contains(got, "<strong>bold</strong>") || !strings.Contains(got, "<em>emphasized</em>") {
		t.Fatalf("CommonMark inline formatting was not rendered: %q", got)
	}
}
