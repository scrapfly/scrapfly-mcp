package scrapflyprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	scrapfly "github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
)

// pagelessBrowser serves a Cloud Browser session that starts with no page, as a direct allocation does: getTargets lists
// none, createTarget opens one. It records the target_url it was connected with and the methods it was sent.
type pagelessBrowser struct {
	mu        sync.Mutex
	targetURL string
	methods   []string
}

func (b *pagelessBrowser) sent(method string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.methods {
		if m == method {
			return true
		}
	}
	return false
}

func (b *pagelessBrowser) routedFor() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.targetURL
}

func (b *pagelessBrowser) serve(t *testing.T) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.targetURL = r.URL.Query().Get("target_url")
		b.mu.Unlock()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var command struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := json.Unmarshal(raw, &command); err != nil {
				return
			}
			b.mu.Lock()
			b.methods = append(b.methods, command.Method)
			b.mu.Unlock()
			result := `{}`
			switch command.Method {
			case "Target.getTargets":
				result = `{"targetInfos":[{"targetId":"worker","type":"service_worker","url":""}]}`
			case "Target.createTarget":
				result = `{"targetId":"opened-tab"}`
			case "Target.attachToTarget":
				result = `{"sessionId":"page-session"}`
			}
			if err := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, command.ID, result))); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestCloudBrowserOpenRoutesForItsPageAndOpensATabInASessionWithNone(t *testing.T) {
	var cloudBrowser pagelessBrowser
	server := cloudBrowser.serve(t)
	client, err := scrapfly.NewWithHost("scp-test-key", server.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCloudBrowserHost(strings.Replace(server.URL, "http://", "ws://", 1))
	getter := func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
		return client, nil
	}
	provider := NewScrapflyToolProvider(client, getter, log.New(io.Discard, "", 0))
	t.Cleanup(func() {
		if value, ok := browser.Store.Load("opened-tab"); ok {
			value.(*browser.Session).Close()
		}
	})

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

func TestClosingAnOpenedSessionForgetsIt(t *testing.T) {
	var cloudBrowser pagelessBrowser
	server := cloudBrowser.serve(t)
	client, err := scrapfly.NewWithHost("scp-test-key", server.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCloudBrowserHost(strings.Replace(server.URL, "http://", "ws://", 1))
	getter := func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
		return client, nil
	}
	provider := NewScrapflyToolProvider(client, getter, log.New(io.Discard, "", 0))
	t.Cleanup(func() {
		if value, ok := browser.Store.Load("opened-tab"); ok {
			value.(*browser.Session).Close()
			browser.Store.Delete("opened-tab")
		}
	})
	if result, _, err := provider.CloudBrowserOpen(context.Background(), nil, CloudBrowserOpenInput{URL: "https://web-scraping.dev/products"}); err != nil || result.IsError {
		t.Fatalf("open failed: %v %+v", err, result)
	}

	if result, _, err := provider.CloudBrowserClose(context.Background(), nil, CloudBrowserCloseInput{SessionID: "opened-tab"}); err != nil || result.IsError {
		t.Fatalf("close failed: %v %+v", err, result)
	}

	if _, ok := browser.Store.Load("opened-tab"); ok {
		t.Fatal("the closed session is still stored: the session tools would drive its dead connection")
	}
}
