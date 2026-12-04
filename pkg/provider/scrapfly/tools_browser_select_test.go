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
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	scrapfly "github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
)

// selectPage serves a page whose snapshot lists a <select> under uid 7 (backend node 42). Runtime.callFunctionOn
// answers answer, and records the object and the arguments it was called with.
type selectPage struct {
	answer string

	mu        sync.Mutex
	objectID  string
	arguments json.RawMessage
}

func (p *selectPage) called() (string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.objectID, string(p.arguments)
}

func (p *selectPage) result(method string, params json.RawMessage) string {
	switch method {
	case "Accessibility.getFullAXTree":
		return `{"nodes":[{"nodeId":"7","ignored":false,"backendDOMNodeId":42}]}`
	case "DOM.resolveNode":
		var resolve struct {
			BackendNodeID int64 `json:"backendNodeId"`
		}
		json.Unmarshal(params, &resolve)
		return fmt.Sprintf(`{"object":{"objectId":"node-%d"}}`, resolve.BackendNodeID)
	case "Runtime.callFunctionOn":
		var call struct {
			ObjectID  string          `json:"objectId"`
			Arguments json.RawMessage `json:"arguments"`
		}
		json.Unmarshal(params, &call)
		p.mu.Lock()
		p.objectID, p.arguments = call.ObjectID, call.Arguments
		p.mu.Unlock()
		return p.answer
	}
	return `{}`
}

// open stores a session of the provider's key on the page.
func (p *selectPage) open(t *testing.T) {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			answer := fmt.Sprintf(`{"id":%d,"result":%s}`, command.ID, p.result(command.Method, command.Params))
			if err := conn.WriteMessage(websocket.TextMessage, []byte(answer)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	session := &browser.Session{SessionID: t.Name(), Owner: browser.OwnerKey("scp-test-key"), CdpConn: conn, ExpiresAt: time.Now().Add(time.Hour)}
	session.StartReader()
	browser.Store.Store(t.Name(), session)
	t.Cleanup(session.Close)
}

func callInteractionTool(t *testing.T, name, arguments string) *mcp.CallToolResult {
	t.Helper()
	tool := browserInteractionTools(keyedProvider(t))[name]
	if tool == nil {
		t.Fatalf("no %s tool", name)
	}
	result, err := tool.Handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(arguments)}})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func resultText(result *mcp.CallToolResult) string {
	var text strings.Builder
	for _, part := range result.Content {
		if content, ok := part.(*mcp.TextContent); ok {
			text.WriteString(content.Text)
		}
	}
	return text.String()
}

func TestDropdownOptionsAnswersTheOptionsOfTheSnapshotsElement(t *testing.T) {
	page := &selectPage{answer: `{"result":{"type":"object","value":[{"value":"1","label":"One","selected":true}]}}`}
	page.open(t)

	result := callInteractionTool(t, "dropdown_options", `{"uid":"7"}`)

	if result.IsError || !strings.Contains(resultText(result), `"label":"One"`) {
		t.Fatalf("dropdown_options answered %q", resultText(result))
	}
	if object, _ := page.called(); object != "node-42" {
		t.Fatalf("the function ran on %q, not on uid 7's node", object)
	}
}

func TestSelectOptionPicksTheValueOnTheSnapshotsElement(t *testing.T) {
	page := &selectPage{answer: `{"result":{"type":"object","value":{"value":"3","label":"Three"}}}`}
	page.open(t)

	result := callInteractionTool(t, "select_option", `{"uid":"7","value":"3"}`)

	if result.IsError || !strings.Contains(resultText(result), `"label":"Three"`) {
		t.Fatalf("select_option answered %q", resultText(result))
	}
	if object, arguments := page.called(); object != "node-42" || arguments != `[{"value":"3"}]` {
		t.Fatalf("the function ran on %q with %s", object, arguments)
	}
}

func TestSelectOptionAnswersWhatThePageThrew(t *testing.T) {
	page := &selectPage{answer: `{"result":{"type":"object"},"exceptionDetails":{"text":"Uncaught","exception":{"description":"Error: no option \"4\""}}}`}
	page.open(t)

	result := callInteractionTool(t, "select_option", `{"uid":"7","value":"4"}`)

	if !result.IsError || !strings.Contains(resultText(result), `no option "4"`) {
		t.Fatalf("select_option answered %q", resultText(result))
	}
}

func TestDropdownOptionsRefusesAUidThePageDoesNotHave(t *testing.T) {
	page := &selectPage{answer: `{"result":{"type":"object","value":[]}}`}
	page.open(t)

	result := callInteractionTool(t, "dropdown_options", `{"uid":"99"}`)

	if !result.IsError || !strings.Contains(resultText(result), "no element 99") {
		t.Fatalf("dropdown_options answered %q", resultText(result))
	}
}

func TestClosingASessionKeepsTheInteractionToolsPublished(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(api.Close)
	client, err := scrapfly.NewWithHost("scp-test-key", api.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCloudBrowserHost(api.URL)
	getter := func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
		return client, nil
	}
	provider := NewScrapflyToolProvider(client, getter, log.New(io.Discard, "", 0))
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	for _, tool := range provider.ToolSet() {
		server.AddTool(tool.Tool, tool.Handler)
	}
	provider.SetMCPServer(server)

	if result, _, err := provider.CloudBrowserClose(context.Background(), nil, CloudBrowserCloseInput{SessionID: "gone"}); err != nil || result.IsError {
		t.Fatalf("close failed: %v %+v", err, result)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	published := map[string]bool{}
	for _, tool := range listed.Tools {
		published[tool.Name] = true
	}
	for name := range provider.dynamicInteractionTools() {
		if !published[name] {
			t.Errorf("%s is no longer published after a session closed", name)
		}
	}
}
