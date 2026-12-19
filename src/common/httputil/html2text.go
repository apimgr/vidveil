// SPDX-License-Identifier: MIT
// Package httputil provides HTTP to text conversion for terminal output
// See AI.md PART 14
package httputil

import (
	"golang.org/x/net/html"
	"strings"
)

// HTML2TextConverter converts rendered HTML to beautiful terminal text
// This is a custom Go function per AI.md - NOT a library wrapper
func HTML2TextConverter(htmlContent string, width int) string {
	doc, err := html.Parse(strings.NewReader(htmlContent))
	if err != nil {
		return stripTags(htmlContent)
	}

	var buf strings.Builder
	convertNode(&buf, doc, width, 0)
	return buf.String()
}

// convertNode recursively converts HTML nodes to formatted text
func convertNode(buf *strings.Builder, n *html.Node, width, indent int) {
	switch n.Type {
	case html.ElementNode:
		if convertElement(buf, n, width, indent) {
			return
		}
		convertChildren(buf, n, width, indent)
	case html.TextNode:
		convertTextNode(buf, n)
	default:
		convertChildren(buf, n, width, indent)
	}
}

func convertElement(buf *strings.Builder, node *html.Node, width, indent int) bool {
	switch node.Data {
	case "h1", "h2", "h3":
		convertHeading(buf, node, width)
	case "p":
		buf.WriteString(wordWrap(getTextContent(node), width-indent) + "\n\n")
	case "ul", "ol":
		convertList(buf, node, width, indent, node.Data == "ol")
	case "a":
		convertAnchor(buf, node)
	case "strong", "b", "em", "i", "code":
		convertInlineFormat(buf, node)
	case "pre":
		convertPreformatted(buf, node)
	case "table":
		convertTable(buf, node, width)
	case "hr":
		buf.WriteString(strings.Repeat("─", width) + "\n\n")
	case "blockquote":
		convertBlockquote(buf, node, width)
	case "br":
		buf.WriteString("\n")
	case "form", "input", "button", "select", "textarea", "script", "style", "noscript":
		return true
	default:
		return false
	}
	return true
}

func convertHeading(buf *strings.Builder, node *html.Node, width int) {
	text := getTextContent(node)
	switch node.Data {
	case "h1":
		line := strings.Repeat("═", width)
		buf.WriteString(line + "\n")
		buf.WriteString(centerText(strings.ToUpper(text), width) + "\n")
		buf.WriteString(line + "\n\n")
	case "h2":
		buf.WriteString("─── " + text + " ───\n\n")
	case "h3":
		buf.WriteString("► " + text + "\n\n")
	}
}

func convertAnchor(buf *strings.Builder, node *html.Node) {
	text := getTextContent(node)
	if href := getAttr(node, "href"); href != "" {
		buf.WriteString(text + " [" + href + "]")
		return
	}
	buf.WriteString(text)
}

func convertInlineFormat(buf *strings.Builder, node *html.Node) {
	text := getTextContent(node)
	switch node.Data {
	case "strong", "b":
		buf.WriteString("*" + text + "*")
	case "em", "i":
		buf.WriteString("_" + text + "_")
	case "code":
		buf.WriteString("`" + text + "`")
	}
}

func convertPreformatted(buf *strings.Builder, node *html.Node) {
	for _, line := range strings.Split(getTextContent(node), "\n") {
		buf.WriteString("    " + line + "\n")
	}
	buf.WriteString("\n")
}

func convertBlockquote(buf *strings.Builder, node *html.Node, width int) {
	for _, line := range strings.Split(wordWrap(getTextContent(node), width-4), "\n") {
		buf.WriteString("│ " + line + "\n")
	}
	buf.WriteString("\n")
}

func convertTextNode(buf *strings.Builder, node *html.Node) {
	if text := strings.TrimSpace(node.Data); text != "" {
		buf.WriteString(text)
	}
}

func convertChildren(buf *strings.Builder, node *html.Node, width, indent int) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		convertNode(buf, child, width, indent)
	}
}

// convertList converts ul/ol to text with bullets/numbers
func convertList(buf *strings.Builder, n *html.Node, width, indent int, ordered bool) {
	num := 1
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "li" {
			text := getTextContent(c)
			prefix := "  • "
			if ordered {
				prefix = "  " + string(rune('0'+num)) + ". "
				num++
			}
			wrapped := wordWrap(text, width-indent-len(prefix))
			lines := strings.Split(wrapped, "\n")
			for i, line := range lines {
				if i == 0 {
					buf.WriteString(prefix + line + "\n")
				} else {
					buf.WriteString(strings.Repeat(" ", len(prefix)) + line + "\n")
				}
			}
		}
	}
	buf.WriteString("\n")
}

// convertTable converts HTML table to ASCII table
func convertTable(buf *strings.Builder, n *html.Node, width int) {
	rows := collectTableRows(n)
	if len(rows) == 0 {
		return
	}
	colWidths := tableColumnWidths(rows)
	if len(colWidths) == 0 {
		return
	}
	for i, row := range rows {
		if i == 0 {
			writeTableBorder(buf, colWidths, "┌", "┬", "┐")
		}
		writeTableRow(buf, row, colWidths)
		if i == 0 && len(rows) > 1 {
			writeTableBorder(buf, colWidths, "├", "┼", "┤")
		}
	}
	writeTableBorder(buf, colWidths, "└", "┴", "┘")
	buf.WriteString("\n")
}

func collectTableRows(node *html.Node) [][]string {
	var rows [][]string
	var collect func(*html.Node)
	collect = func(current *html.Node) {
		if current.Type == html.ElementNode && current.Data == "tr" {
			row := tableRowCells(current)
			if len(row) > 0 {
				rows = append(rows, row)
			}
			return
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	collect(node)
	return rows
}

func tableRowCells(node *html.Node) []string {
	var cells []string
	for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type == html.ElementNode && (cell.Data == "th" || cell.Data == "td") {
			cells = append(cells, getTextContent(cell))
		}
	}
	return cells
}

func tableColumnWidths(rows [][]string) []int {
	columns := 0
	for _, row := range rows {
		if len(row) > columns {
			columns = len(row)
		}
	}
	widths := make([]int, columns)
	for _, row := range rows {
		for index, cell := range row {
			if len(cell) > widths[index] {
				widths[index] = len(cell)
			}
		}
	}
	return widths
}

func writeTableBorder(buf *strings.Builder, widths []int, left, separator, right string) {
	buf.WriteString(left)
	for index, width := range widths {
		buf.WriteString(strings.Repeat("─", width+2))
		if index < len(widths)-1 {
			buf.WriteString(separator)
		}
	}
	buf.WriteString(right + "\n")
}

func writeTableRow(buf *strings.Builder, row []string, widths []int) {
	cells := append(append([]string(nil), row...), make([]string, len(widths)-len(row))...)
	buf.WriteString("│")
	for index, cell := range cells {
		buf.WriteString(" " + cell + strings.Repeat(" ", widths[index]-len(cell)+1) + "│")
	}
	buf.WriteString("\n")
}

// getTextContent recursively gets text content from node
func getTextContent(n *html.Node) string {
	var buf strings.Builder
	var extract func(*html.Node)
	extract = func(node *html.Node) {
		if node.Type == html.TextNode {
			buf.WriteString(node.Data)
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			extract(c)
		}
	}
	extract(n)
	return strings.TrimSpace(buf.String())
}

// getAttr gets attribute value from node
func getAttr(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

// centerText centers text in given width
func centerText(text string, width int) string {
	if len(text) >= width {
		return text
	}
	padding := (width - len(text)) / 2
	return strings.Repeat(" ", padding) + text
}

// wordWrap wraps text to given width
func wordWrap(text string, width int) string {
	if width <= 0 {
		width = 80
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return ""
	}

	var lines []string
	var currentLine strings.Builder

	for _, word := range words {
		if currentLine.Len()+len(word)+1 > width {
			if currentLine.Len() > 0 {
				lines = append(lines, currentLine.String())
				currentLine.Reset()
			}
		}
		if currentLine.Len() > 0 {
			currentLine.WriteString(" ")
		}
		currentLine.WriteString(word)
	}
	if currentLine.Len() > 0 {
		lines = append(lines, currentLine.String())
	}

	return strings.Join(lines, "\n")
}

// stripTags is a basic fallback for malformed HTML
func stripTags(html string) string {
	return strings.TrimSpace(html)
}
