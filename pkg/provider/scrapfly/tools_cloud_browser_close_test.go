package scrapflyprovider

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
)

func TestClosingAnOpenedSessionForgetsIt(t *testing.T) {
	cloudBrowser := &fakeBrowser{answer: pagelessBrowser}
	provider := providerOnBrowser(t, cloudBrowser.serve(t))
	forgetOpenedTab(t)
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

func TestClosingASessionKeepsTheInteractionToolsPublished(t *testing.T) {
	provider := providerOnBrowser(t, (&fakeBrowser{answer: pagelessBrowser}).serve(t))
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
