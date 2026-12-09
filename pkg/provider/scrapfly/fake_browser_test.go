package scrapflyprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	scrapfly "github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
)

// fakeBrowser is a Cloud Browser over a websocket that answers each command with the result answer gives for its method
// and params. It records the target_url it was connected with and the methods it was sent.
type fakeBrowser struct {
	answer func(method string, params json.RawMessage) string
	// rest is the body of the answer to a request that is no websocket upgrade.
	rest string

	mu        sync.Mutex
	targetURL string
	upgrade   *http.Request
	methods   []string
}

// serve starts the browser; a request that is no websocket upgrade gets a 200 with rest.
func (b *fakeBrowser) serve(t *testing.T) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			_, _ = io.WriteString(w, b.rest)
			return
		}
		b.mu.Lock()
		b.targetURL = r.URL.Query().Get("target_url")
		b.upgrade = r.Clone(context.Background())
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
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(raw, &command); err != nil {
				return
			}
			b.mu.Lock()
			b.methods = append(b.methods, command.Method)
			b.mu.Unlock()
			answer := fmt.Sprintf(`{"id":%d,"result":%s}`, command.ID, b.answer(command.Method, command.Params))
			if err := conn.WriteMessage(websocket.TextMessage, []byte(answer)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (b *fakeBrowser) sent(method string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.methods, method)
}

// dialed is the WebSocket upgrade request the browser was connected with, nil before one.
func (b *fakeBrowser) dialed() *http.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.upgrade
}

func (b *fakeBrowser) routedFor() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.targetURL
}

// storeSession stores, under id, a session of owner connected to server.
func storeSession(t *testing.T, server *httptest.Server, id, owner string) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	session := &browser.Session{SessionID: id, Owner: owner, CdpConn: conn, ExpiresAt: time.Now().Add(time.Hour)}
	session.StartReader()
	browser.Store.Store(id, session)
	t.Cleanup(session.Close)
}

// providerOnBrowser returns a provider whose client, of key scp-test-key, has server for its API and its Cloud Browser,
// and which waits for no page load.
func providerOnBrowser(t *testing.T, server *httptest.Server) *ScrapflyToolProvider {
	t.Helper()
	client, err := scrapfly.NewWithHost("scp-test-key", server.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCloudBrowserHost(strings.Replace(server.URL, "http://", "ws://", 1))
	getter := func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
		return client, nil
	}
	provider := NewScrapflyToolProvider(client, getter, log.New(io.Discard, "", 0))
	provider.pageLoadWait = 0
	return provider
}
