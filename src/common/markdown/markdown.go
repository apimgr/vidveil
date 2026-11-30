// Package markdown renders Markdown with Goldmark and sanitizes all output.
package markdown

import (
	"bytes"
	"html/template"
	"net/url"
	"strings"

	"github.com/apimgr/vidveil/src/common/sanitize"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// ToHTML converts CommonMark to sanitized HTML using the strict allowlist.
func ToHTML(src string) template.HTML {
	return render(src, false)
}

// ToDocumentHTML converts CommonMark to sanitized document HTML, shifting
// headings down two levels to preserve the page heading hierarchy.
func ToDocumentHTML(src string) template.HTML {
	return render(src, true)
}

func render(src string, document bool) template.HTML {
	if strings.TrimSpace(src) == "" {
		return template.HTML("")
	}

	source := []byte(src)
	parser := goldmark.New(goldmark.WithExtensions(extension.Table))
	var output bytes.Buffer
	if document {
		doc := parser.Parser().Parse(text.NewReader(source))
		if err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if heading, ok := node.(*ast.Heading); entering && ok {
				if heading.Level > 4 {
					heading.Level = 6
				} else {
					heading.Level += 2
				}
			}
			return ast.WalkContinue, nil
		}); err != nil {
			return sanitize.Document("")
		}
		if err := parser.Renderer().Render(&output, source, doc); err != nil {
			return sanitize.Document("")
		}
		return sanitize.Document(addExternalLinkRel(output.String()))
	}
	if err := parser.Convert(source, &output); err != nil {
		return sanitize.HTML("")
	}
	return sanitize.HTML(addExternalLinkRel(output.String()))
}

func addExternalLinkRel(markup string) string {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(markup), context)
	if err != nil {
		return markup
	}
	var updateLinks func(*html.Node)
	updateLinks = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "a" {
			for index := range node.Attr {
				if node.Attr[index].Key != "href" {
					continue
				}
				parsed, parseErr := url.Parse(node.Attr[index].Val)
				if parseErr == nil && parsed.Host != "" && (parsed.Scheme == "https" || parsed.Scheme == "http") {
					setLinkRel(node, "noopener noreferrer nofollow ugc")
				}
				break
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			updateLinks(child)
		}
	}
	for _, node := range nodes {
		updateLinks(node)
	}
	var output bytes.Buffer
	for _, node := range nodes {
		if err := html.Render(&output, node); err != nil {
			return markup
		}
	}
	return output.String()
}

func setLinkRel(node *html.Node, value string) {
	for index := range node.Attr {
		if node.Attr[index].Key == "rel" {
			node.Attr[index].Val = value
			return
		}
	}
	node.Attr = append(node.Attr, html.Attribute{Key: "rel", Val: value})
}
