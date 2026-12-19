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

// ToDocumentHTML converts CommonMark to sanitized document HTML with page-safe
// heading levels.
func ToDocumentHTML(src string) template.HTML {
	return render(src, true)
}

// RelevelHTMLHeadings moves fragment headings below the page title and card heading.
func RelevelHTMLHeadings(markup string) string {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(markup), context)
	if err != nil {
		return markup
	}
	var headings []*html.Node
	var collect func(*html.Node)
	collect = func(node *html.Node) {
		if node.Type == html.ElementNode && isHeading(node.Data) {
			headings = append(headings, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	for _, node := range nodes {
		collect(node)
	}
	levels := make([]int, len(headings))
	for index, heading := range headings {
		levels[index] = headingLevel(heading.Data)
	}
	for index, level := range relevelHeadingLevels(levels) {
		name := "h" + string(rune('0'+level))
		headings[index].Data = name
		headings[index].DataAtom = atom.Lookup([]byte(name))
	}
	var output bytes.Buffer
	for _, node := range nodes {
		if err := html.Render(&output, node); err != nil {
			return markup
		}
	}
	return output.String()
}

func isHeading(name string) bool {
	return len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6'
}

func headingLevel(name string) int {
	return int(name[1] - '0')
}

func relevelHeadingLevels(levels []int) []int {
	if len(levels) == 0 {
		return levels
	}
	minimum := levels[0]
	for _, level := range levels[1:] {
		if level < minimum {
			minimum = level
		}
	}
	result := make([]int, len(levels))
	previousOriginal, previousResult := 0, 0
	for index, level := range levels {
		next := 3 + level - minimum
		if level > previousOriginal && previousResult > 0 && next > previousResult+1 {
			next = previousResult + 1
		}
		if next > 6 {
			next = 6
		}
		result[index] = next
		previousOriginal, previousResult = level, next
	}
	return result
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
		var headings []*ast.Heading
		if err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if heading, ok := node.(*ast.Heading); entering && ok {
				headings = append(headings, heading)
			}
			return ast.WalkContinue, nil
		}); err != nil {
			return sanitize.Document("")
		}
		levels := make([]int, len(headings))
		for index, heading := range headings {
			levels[index] = heading.Level
		}
		for index, level := range relevelHeadingLevels(levels) {
			headings[index].Level = level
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
