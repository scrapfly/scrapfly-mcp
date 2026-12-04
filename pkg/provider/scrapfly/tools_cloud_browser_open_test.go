package scrapflyprovider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
)

// pagelessBrowser answers as a Cloud Browser session that starts with no page, as a direct allocation does:
// getTargets lists none, createTarget opens one.
func pagelessBrowser(method string, _ json.RawMessage) string {
	switch method {
	case "Target.getTargets":
		return `{"targetInfos":[{"targetId":"worker","type":"service_worker","url":""}]}`
	case "Target.createTarget":
		return `{"targetId":"opened-tab"}`
	case "Target.attachToTarget":
		return `{"sessionId":"page-session"}`
	}
	return `{}`
}

// forgetOpenedTab closes and forgets the session the open tests open, once the test ends.
func forgetOpenedTab(t *testing.T) {
	t.Cleanup(func() {
		if value, ok := browser.Store.Load("opened-tab"); ok {
			value.(*browser.Session).Close()
			browser.Store.Delete("opened-tab")
		}
	})
}

func TestCloudBrowserOpenRoutesForItsPageAndOpensATabInASessionWithNone(t *testing.T) {
	cloudBrowser := &fakeBrowser{answer: pagelessBrowser}
	provider := providerOnBrowser(t, cloudBrowser.serve(t))
	forgetOpenedTab(t)

	result, _, err := provider.CloudBrowserOpen(context.Background(), nil, CloudBrowserOpenInput{URL: "https://web-scraping.dev/products"})

	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("open failed: %+v", result.Content)
	}
	if !cloudBrowser.sent("Target.createTarget") {
		t.Fatal("no tab was opened in a session with none")
	}
	if routed := cloudBrowser.routedFor(); routed != "https://web-scraping.dev/products" {
		t.Fatalf("the session was routed for %q, not for the page it opens on", routed)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"session_id": "opened-tab"`) {
		t.Fatalf("the session is not the opened tab: %s", text)
	}
}
