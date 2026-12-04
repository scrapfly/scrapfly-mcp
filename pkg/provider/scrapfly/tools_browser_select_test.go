package scrapflyprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	page := &fakeBrowser{answer: p.result}
	storeSession(t, page.serve(t), t.Name(), browser.OwnerKey("scp-test-key"))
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
