//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// axeCoreFiles pins the accessibility engine to the vendored upstream release.
//
//go:embed vendor/axe.min.js
var axeCoreFiles embed.FS

const axeCoreVersion = "4.13.0"
const axeCoreSHA256 = "c24f097bd2f451d4f933e8bc7d8d539f8672a2ebcb5cc9f9f3eec8ca9470a0c1"

func TestBrowserAccessibilityAxeAndContrast(t *testing.T) {
	axe, err := axeCoreFiles.ReadFile("vendor/axe.min.js")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(axe)
	if got := hex.EncodeToString(hash[:]); got != axeCoreSHA256 {
		t.Fatalf("vendored axe-core %s sha256 = %s, want %s", axeCoreVersion, got, axeCoreSHA256)
	}
	axeScript := string(axe)
	host, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"/", "/search?q=accessibility", "/favorites", "/age-verify",
		"/server/about", "/server/contact", "/server/dpo", "/server/help",
		"/server/help/mcp", "/server/privacy", "/server/preferences",
		"/server/preferences/sync", "/server/preferences/tokens",
		"/server/security", "/server/security/policy", "/server/security/thanks",
		"/server/terms", "/server/docs/swagger", "/server/docs/graphql",
		"/server/healthz", "/definitely-not-a-route",
	}
	tab := newTabWithTimeout(t, 10*time.Minute)
	for _, theme := range []string{"dark", "light"} {
		for _, width := range []int64{320, 768, 1280} {
			for _, pagePath := range paths {
				t.Run(theme+"-"+strconv.Itoa(int(width))+pagePath, func(t *testing.T) {
					var raw string
					err := chromedp.Run(tab.ctx,
						chromedp.EmulateViewport(width, 812),
						network.SetCookie("theme", theme).WithDomain(host.Hostname()).WithPath("/"),
						chromedp.Navigate(s.browserBase+pagePath),
						chromedp.WaitReady("body", chromedp.ByQuery),
						chromedp.Evaluate(`(() => {
							const header = document.querySelector('.site-header');
							const children = header ? Array.from(header.children).filter(element => {
								const box = element.getBoundingClientRect();
								return getComputedStyle(element).display !== 'none' && box.width > 0 && box.height > 0;
							}) : [];
							const boxes = children.map(element => element.getBoundingClientRect());
							return JSON.stringify({
								viewport: document.documentElement.clientWidth,
								document: document.documentElement.scrollWidth,
								headerChildren: boxes.map(box => ({top: box.top, bottom: box.bottom})),
							});
						})()`, &raw),
						chromedp.ActionFunc(func(context.Context) error {
							var layout struct {
								Viewport       int `json:"viewport"`
								Document       int `json:"document"`
								HeaderChildren []struct {
									Top    float64 `json:"top"`
									Bottom float64 `json:"bottom"`
								} `json:"headerChildren"`
							}
							if err := json.Unmarshal([]byte(raw), &layout); err != nil {
								return err
							}
							if layout.Document > layout.Viewport {
								t.Errorf("%s theme %s at %dpx: document width %d exceeds viewport %d", pagePath, theme, width, layout.Document, layout.Viewport)
							}
							if len(layout.HeaderChildren) == 0 {
								t.Errorf("%s theme %s at %dpx: shared header is missing children", pagePath, theme, width)
								return nil
							}
							maxTop := layout.HeaderChildren[0].Top
							minBottom := layout.HeaderChildren[0].Bottom
							for _, box := range layout.HeaderChildren[1:] {
								if box.Top > maxTop {
									maxTop = box.Top
								}
								if box.Bottom < minBottom {
									minBottom = box.Bottom
								}
							}
							if maxTop > minBottom {
								t.Errorf("%s theme %s at %dpx: shared header children do not share one row", pagePath, theme, width)
							}
							return nil
						}),
						chromedp.ActionFunc(func(ctx context.Context) error {
							if pagePath == "/server/docs/swagger" {
								return chromedp.Run(ctx, chromedp.WaitVisible(".swagger-ui .opblock", chromedp.ByQuery))
							}
							if pagePath == "/server/docs/graphql" {
								return chromedp.Run(ctx, chromedp.WaitVisible(".graphiql-container .CodeMirror-scroll", chromedp.ByQuery))
							}
							return nil
						}),
						chromedp.Evaluate(`document.getAnimations().forEach(animation => { if (animation.effect.getComputedTiming().endTime !== Infinity) animation.finish(); })`, nil),
						chromedp.Evaluate(axeScript, nil),
						chromedp.Evaluate(`axe.run(document, {runOnly: {type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']}}).then(r => JSON.stringify(r.violations.map(v => ({id:v.id, impact:v.impact, help:v.help, nodes:v.nodes.map(n => ({target:n.target, summary:n.failureSummary}))}))))`, &raw,
							func(params *runtime.EvaluateParams) *runtime.EvaluateParams { return params.WithAwaitPromise(true) }),
					)
					if err != nil {
						t.Fatalf("axe-core %s on %s at %dpx in %s theme: %v", axeCoreVersion, pagePath, width, theme, err)
					}
					var violations []struct {
						ID     string `json:"id"`
						Impact string `json:"impact"`
						Help   string `json:"help"`
						Nodes  []struct {
							Target  []string `json:"target"`
							Summary string   `json:"summary"`
						} `json:"nodes"`
					}
					if err := json.Unmarshal([]byte(raw), &violations); err != nil {
						t.Fatalf("decode axe-core violations for %s: %v", pagePath, err)
					}
					for _, violation := range violations {
						var nodes []string
						for _, node := range violation.Nodes {
							nodes = append(nodes, strings.Join(node.Target, ", ")+": "+node.Summary)
						}
						t.Errorf("%s theme %s at %dpx: axe %s (%s): %s; %s", theme, pagePath, width, violation.ID, violation.Impact, violation.Help, strings.Join(nodes, " | "))
					}
				})
			}
		}
	}
}
