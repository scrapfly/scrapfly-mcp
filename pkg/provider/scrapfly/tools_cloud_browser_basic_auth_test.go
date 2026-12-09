package scrapflyprovider

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	scrapfly "github.com/scrapfly/go-scrapfly"
)

// callerProviderOnBrowser returns a provider whose own client holds an operator key while each call gets a client of
// key scp-test-key, both on server, as in per-request key mode.
func callerProviderOnBrowser(t *testing.T, server string) *ScrapflyToolProvider {
	t.Helper()
	clientOf := func(key string) *scrapfly.Client {
		client, err := scrapfly.NewWithHost(key, server, true)
		if err != nil {
			t.Fatal(err)
		}
		client.SetCloudBrowserHost(strings.Replace(server, "http://", "ws://", 1))
		return client
	}
	caller := clientOf("scp-test-key")
	getter := func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
		return caller, nil
	}
	provider := NewScrapflyToolProvider(clientOf("scp-operator-key"), getter, log.New(io.Discard, "", 0))
	provider.pageLoadWait = 0
	return provider
}

func TestCloudBrowserBasicAuth(t *testing.T) {
	open := func(provider *ScrapflyToolProvider) (*mcp.CallToolResult, error) {
		result, _, err := provider.CloudBrowserOpen(context.Background(), nil, CloudBrowserOpenInput{URL: "https://web-scraping.dev/products"})
		return result, err
	}
	unblock := func(provider *ScrapflyToolProvider) (*mcp.CallToolResult, error) {
		result, _, err := provider.BrowserUnblock(context.Background(), nil, BrowserUnblockInput{URL: "https://web-scraping.dev/products"})
		return result, err
	}
	cases := []struct {
		name          string
		call          func(*ScrapflyToolProvider) (*mcp.CallToolResult, error)
		basicAuth     bool
		authorization string
		key           string
	}{
		{"open off", open, false, "", "scp-test-key"},
		{"open on", open, true, "Basic c2NwLXRlc3Qta2V5Og==", ""},
		{"unblock off", unblock, false, "", "scp-test-key"},
		{"unblock on", unblock, true, "Basic c2NwLXRlc3Qta2V5Og==", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cloudBrowser := &fakeBrowser{answer: pagelessBrowser, rest: `{"session_id":"unblocked","ws_url":"ws://unused"}`}
			provider := callerProviderOnBrowser(t, cloudBrowser.serve(t).URL)
			provider.BrowserBasicAuth = tc.basicAuth
			forgetOpenedTab(t)

			if _, err := tc.call(provider); err != nil {
				t.Fatal(err)
			}

			upgrade := cloudBrowser.dialed()
			if upgrade == nil {
				t.Fatal("the Cloud Browser was not dialed")
			}
			if got := upgrade.Header.Get("Authorization"); got != tc.authorization {
				t.Errorf("Authorization = %q, want %q", got, tc.authorization)
			}
			query := upgrade.URL.Query()
			if query.Get("api_key") != tc.key || query.Has("key") || query.Has("basic_auth") {
				t.Errorf("dialed query = %v, want api_key %q and no other key", query, tc.key)
			}
		})
	}
}

func TestCloudBrowserOpenCanceledDialsNothing(t *testing.T) {
	cloudBrowser := &fakeBrowser{answer: pagelessBrowser}
	provider := providerOnBrowser(t, cloudBrowser.serve(t))
	forgetOpenedTab(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, _, err := provider.CloudBrowserOpen(ctx, nil, CloudBrowserOpenInput{URL: "https://web-scraping.dev/products"})

	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("a canceled request opened a session")
	}
	if cloudBrowser.dialed() != nil {
		t.Fatal("a canceled request dialed the Cloud Browser")
	}
}
