package scrapflyprovider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	scrapfly "github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/resources"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/schemas"
)

// The scraping tools must not require an attestation argument: a value gated
// on a fixed magic prefix, or tool output addressed to the model, reads as
// prompt injection to MCP clients and gets the tools refused.
const attestationPrefix = "i_know_what_i_am_doing"

func propertyNames(s *jsonschema.Schema) []string {
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	return names
}

func scrapingToolSchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"web_scrape":   schemas.MustRefineScrapingToolInputSchema[ScrapeToolInput](),
		"web_get_page": schemas.MustRefineScrapingToolInputSchema[GetPageToolInput](),
	}
}

// Only ScrapeToolInput exposes the anti-bot toggle; web_get_page keeps the
// Unblocker on without a new pool and declares neither name.
func unblockerToolSchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"web_scrape": schemas.MustRefineScrapingToolInputSchema[ScrapeToolInput](),
	}
}

func TestScrapingToolSchemasRequireOnlyURL(t *testing.T) {
	for tool, schema := range scrapingToolSchemas() {
		// A required deprecated alias would force every caller to send a name
		// they are being moved off; a required new name breaks pinned callers.
		for _, optional := range []string{"pow", "asp", "unblocker"} {
			if slices.Contains(schema.Required, optional) {
				t.Errorf("%s input schema marks %q as required", tool, optional)
			}
		}
		if !slices.Contains(schema.Required, "url") {
			t.Errorf("%s input schema does not require \"url\": %v", tool, schema.Required)
		}
		if len(schema.Required) != 1 {
			t.Errorf("%s input schema requires more than url: %v", tool, schema.Required)
		}
	}
}

// `pow` stays declared but ignored: the schemas are closed
// (additionalProperties: false), so dropping the property outright would
// reject every caller written against the version that demanded it.
func TestScrapingToolSchemasStillAcceptPoW(t *testing.T) {
	for tool, schema := range scrapingToolSchemas() {
		if !slices.Contains(propertyNames(schema), "pow") {
			t.Errorf("%s input schema no longer accepts \"pow\"; existing callers would be rejected", tool)
		}
	}
}

func TestScrapingInputMapsHaveNoPoWKey(t *testing.T) {
	maps := map[string]map[string]any{
		"ScrapeToolInput":  ScrapeToolInput{}.AsMap(),
		"GetPageToolInput": GetPageToolInput{}.AsMap(),
	}
	for name, m := range maps {
		if _, ok := m["pow"]; ok {
			t.Errorf("%s.AsMap() still carries a \"pow\" key", name)
		}
	}
}

// `asp` is the retired customer-facing name for the unblocker and stays
// declared for the same reason `pow` does: the schemas are closed
// (additionalProperties: false), so dropping the property is a hard call
// rejection for every pinned client that still sends it.
func TestScrapingToolSchemasStillAcceptASP(t *testing.T) {
	for tool, schema := range unblockerToolSchemas() {
		if !slices.Contains(propertyNames(schema), "asp") {
			t.Errorf("%s input schema no longer accepts \"asp\"; existing callers would be rejected", tool)
		}
	}
}

func TestScrapingToolSchemasDeclareUnblocker(t *testing.T) {
	for tool, schema := range unblockerToolSchemas() {
		unblocker, ok := schema.Properties["unblocker"]
		if !ok {
			t.Fatalf("%s input schema does not declare \"unblocker\"", tool)
		}
		if unblocker.Type != "boolean" {
			t.Errorf("%s unblocker is %q, want boolean", tool, unblocker.Type)
		}
		// Neither name may carry a schema Default: the go-sdk applies defaults
		// before unmarshal, so a default makes the property always present and
		// the resolver can no longer tell "omitted" from "sent". The effective
		// default lives in ResolveUnblocker.
		if unblocker.Default != nil {
			t.Errorf("%s unblocker carries a schema default %s; presence-based precedence would break", tool, unblocker.Default)
		}
		if asp := schema.Properties["asp"]; asp != nil && asp.Default != nil {
			t.Errorf("%s asp carries a schema default %s; presence-based precedence would break", tool, asp.Default)
		}
	}
}

// The refinement block is gated on a discriminator property. Gating it on a
// name that is being renamed makes every refinement below vanish silently, so
// assert the refined shapes survive.
func TestScrapeSchemaKeepsRefinementsAfterRename(t *testing.T) {
	schema := schemas.MustRefineScrapingToolInputSchema[ScrapeToolInput]()
	for property, wantTitle := range map[string]string{
		"retry":     "Retry",
		"lang":      "Language",
		"render_js": "Render JavaScript",
		"cookies":   "Cookies",
	} {
		got, ok := schema.Properties[property]
		if !ok {
			t.Errorf("web_scrape lost property %q", property)
			continue
		}
		if got.Title != wantTitle {
			t.Errorf("web_scrape %q was not refined: title %q, want %q", property, got.Title, wantTitle)
		}
	}
	for _, property := range []string{"js_scenario", "screenshots", "screenshot_flags", "headers", "method"} {
		if _, ok := schema.Properties[property]; !ok {
			t.Errorf("web_scrape lost property %q", property)
		}
	}
}

// `unblocker` is what callers say; `asp` is what the Scrapfly API is sent.
// Precedence is presence-based, never an OR, and an explicit false on the
// winning name turns the feature off.
func TestResolveUnblockerPrecedence(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name      string
		asp       *bool
		unblocker *bool
		want      bool
	}{
		{"neither supplied defaults to on", nil, nil, true},
		{"unblocker false alone turns it off", nil, &no, false},
		{"unblocker true alone turns it on", nil, &yes, true},
		{"asp true wins over unblocker false", &yes, &no, true},
		{"asp false wins over unblocker true", &no, &yes, false},
		{"asp false alone turns it off", &no, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveUnblocker(tc.asp, tc.unblocker); got != tc.want {
				t.Errorf("ResolveUnblocker(%v, %v) = %v, want %v", tc.asp, tc.unblocker, got, tc.want)
			}
		})
	}
}

// The resolved value must reach scrapfly.ScrapeConfig.ASP, which serialises to
// the `asp` query parameter, next to the resolved pool. A new pool goes out
// alone; any other call, a public pool name or none, carries the toggle.
func TestScrapeConfigCarriesResolvedUnblocker(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name     string
		input    ScrapeToolInput
		wantASP  bool
		wantPool scrapfly.ProxyPool
	}{
		{"omitted keeps the Unblocker on", ScrapeToolInput{URL: "https://web-scraping.dev"}, true, ""},
		{"unblocker false", ScrapeToolInput{URL: "https://web-scraping.dev", Unblocker: &no}, false, ""},
		{"unblocker true alone", ScrapeToolInput{URL: "https://web-scraping.dev", Unblocker: &yes}, true, ""},
		{"asp false beats unblocker true", ScrapeToolInput{URL: "https://web-scraping.dev", ASP: &no, Unblocker: &yes}, false, ""},
		{"asp true beats unblocker false", ScrapeToolInput{URL: "https://web-scraping.dev", ASP: &yes, Unblocker: &no}, true, ""},
		{"public pool alone keeps the toggle on", ScrapeToolInput{URL: "https://web-scraping.dev", ProxyPool: "public_residential_pool"}, true, "public_residential_pool"},
		{"new pool wins over unblocker false", ScrapeToolInput{URL: "https://web-scraping.dev", ProxyPool: "unblocker", Unblocker: &no}, false, "unblocker"},
		{"new pool wins over asp true", ScrapeToolInput{URL: "https://web-scraping.dev", ProxyPool: "basic", ASP: &yes}, false, "basic"},
		{"unblocker_ultra", ScrapeToolInput{URL: "https://web-scraping.dev", ProxyPool: "unblocker_ultra"}, false, "unblocker_ultra"},
		{"auto wins over unblocker true", ScrapeToolInput{URL: "https://web-scraping.dev", ProxyPool: "auto", Unblocker: &yes}, false, "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := ScrapeConfigFromScrapeToolInput(tc.input)
			if err != nil {
				t.Fatalf("ScrapeConfigFromScrapeToolInput: %v", err)
			}
			if config.ASP != tc.wantASP {
				t.Errorf("config.ASP = %v, want %v", config.ASP, tc.wantASP)
			}
			if config.ProxyPool != tc.wantPool {
				t.Errorf("config.ProxyPool = %q, want %q", config.ProxyPool, tc.wantPool)
			}
			if got, _ := tc.input.AsMap()["asp"].(bool); got != tc.wantASP {
				t.Errorf("AsMap()[\"asp\"] = %v, want %v", got, tc.wantASP)
			}
			if got, _ := tc.input.AsMap()["proxy_pool"].(scrapfly.ProxyPool); got != tc.wantPool {
				t.Errorf("AsMap()[\"proxy_pool\"] = %q, want %q", got, tc.wantPool)
			}
		})
	}
}

// The go-sdk applies schema defaults to the raw argument map and re-marshals
// it before unmarshalling into the input struct (go-sdk mcp/tool.go). A
// Default on either name would land in that map and make both pointers
// non-nil, so precedence has to hold through this path, not just on the Go
// structs.
func TestSchemaDefaultsDoNotForgeUnblockerPresence(t *testing.T) {
	resolved, err := schemas.MustRefineScrapingToolInputSchema[ScrapeToolInput]().Resolve(nil)
	if err != nil {
		t.Fatalf("resolving web_scrape input schema: %v", err)
	}
	for _, tc := range []struct {
		name string
		args string
		want bool
	}{
		{"neither name sent keeps the Unblocker on", `{"url":"https://web-scraping.dev"}`, true},
		// A proxy_pool schema default would let that pool decide and drop this toggle.
		{"unblocker true", `{"url":"https://web-scraping.dev","unblocker":true}`, true},
		{"unblocker false", `{"url":"https://web-scraping.dev","unblocker":false}`, false},
		{"asp false", `{"url":"https://web-scraping.dev","asp":false}`, false},
		{"asp true beats unblocker false", `{"url":"https://web-scraping.dev","asp":true,"unblocker":false}`, true},
		{"asp false beats unblocker true", `{"url":"https://web-scraping.dev","asp":false,"unblocker":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw any
			if err := json.Unmarshal([]byte(tc.args), &raw); err != nil {
				t.Fatalf("unmarshaling arguments: %v", err)
			}
			if err := resolved.ApplyDefaults(&raw); err != nil {
				t.Fatalf("ApplyDefaults: %v", err)
			}
			withDefaults, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("re-marshaling arguments: %v", err)
			}
			var input ScrapeToolInput
			if err := json.Unmarshal(withDefaults, &input); err != nil {
				t.Fatalf("unmarshaling into ScrapeToolInput: %v", err)
			}
			config, err := ScrapeConfigFromScrapeToolInput(input)
			if err != nil {
				t.Fatalf("ScrapeConfigFromScrapeToolInput: %v", err)
			}
			if config.ASP != tc.want {
				t.Errorf("args %s -> config.ASP = %v, want %v (after defaults: %s)", tc.args, config.ASP, tc.want, withDefaults)
			}
		})
	}
}

// The rename is presentational, so nothing but a text assertion guards it: the
// cheat sheet and the tool descriptions are what teaches a model which name to
// use, and every renamed sentence could be reverted with the rest of the suite
// still green. `asp` may still be named as the retired spelling — that
// sentence is the deprecation notice — but the feature is called the unblocker.
func TestModelFacingTextUsesTheCurrentName(t *testing.T) {
	texts := map[string]string{"instruction prompt": resources.InstructionPromptString}
	for name, handled := range staticTools(NewScrapflyToolProvider(nil, nil, nil)) {
		if handled != nil && handled.Tool != nil {
			texts["tool "+name+" description"] = handled.Tool.Description
		}
	}
	for name, text := range texts {
		if strings.Contains(strings.ToLower(text), "anti-scraping") {
			t.Errorf("%s still calls the unblocker \"anti-scraping\"", name)
		}
	}
	if !strings.Contains(strings.ToLower(resources.InstructionPromptString), "unblocker") {
		t.Error("instruction prompt never names the unblocker")
	}
}

func TestInstructionPromptCarriesNoAttestation(t *testing.T) {
	prompt := resources.InstructionPromptString
	if strings.Contains(prompt, attestationPrefix) {
		t.Errorf("instruction prompt still asks the model to attest with %q", attestationPrefix)
	}
	if strings.Contains(strings.ToLower(prompt), "dear assistant") {
		t.Error("instruction prompt addresses the assistant directly; keep it descriptive")
	}
}

// The SDK always populates Params; the progress notifier dereferences it.
func newCallToolRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "test"}}
}

type countingTransport struct{ calls atomic.Int32 }

func (t *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return nil, errors.New("no network in tests")
}

// providerOn returns a tool provider whose client sends every request to transport.
func providerOn(t *testing.T, transport http.RoundTripper) *ScrapflyToolProvider {
	t.Helper()
	client, err := scrapfly.New("test-key")
	if err != nil {
		t.Fatalf("scrapfly.New: %v", err)
	}
	client.SetHTTPClient(&http.Client{Transport: transport})
	return NewScrapflyToolProvider(client, GetDefaultScrapflyClient, log.New(io.Discard, "", 0))
}

func testProvider(t *testing.T) (*ScrapflyToolProvider, *countingTransport) {
	t.Helper()
	transport := &countingTransport{}
	return providerOn(t, transport), transport
}

// A schema check alone would still pass if the runtime gate came back, so
// drive the registered handler with no attestation anywhere and assert it
// reaches the API call.
func TestScrapingHandlersRunWithoutAttestation(t *testing.T) {
	t.Run("web_scrape", func(t *testing.T) {
		p, transport := testProvider(t)
		res, _, _ := ScrapingHandlerFor[ScrapeToolInput](p)(
			context.Background(), newCallToolRequest(), ScrapeToolInput{URL: "https://web-scraping.dev"})
		assertReachedUpstream(t, res, transport)
	})
	t.Run("web_get_page", func(t *testing.T) {
		p, transport := testProvider(t)
		res, _, _ := ScrapingHandlerFor[GetPageToolInput](p)(
			context.Background(), newCallToolRequest(), GetPageToolInput{URL: "https://web-scraping.dev"})
		assertReachedUpstream(t, res, transport)
	})
}

const billedScrapeBody = `{
	"uuid": "00000000-0000-0000-0000-000000000000",
	"config": {"url": "https://web-scraping.dev"},
	"context": {"cost": {"total": 26, "details": [
		{"amount": 1, "code": "BASE", "description": "Scrape request"},
		{"amount": 25, "code": "UNBLOCKER", "description": "Anti-bot bypass"}
	]}},
	"result": {"success": true, "status": "DONE", "status_code": 200,
		"content": "<html></html>", "content_type": "text/html", "format": "text"}
}`

// Drives the registered handler, not LightScrapeResultFromScrapeConfig, so the
// cost also has to survive output schema validation and land in
// structuredContent, which is what clients read.
func TestScrapingToolsReportAPICost(t *testing.T) {
	set, _ := recordedScrapingTools(t)

	for _, name := range []string{"web_scrape", "web_get_page"} {
		t.Run(name, func(t *testing.T) {
			res, err := set[name].Handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
				Name:      name,
				Arguments: json.RawMessage(`{"url":"https://web-scraping.dev"}`),
			}})
			if err != nil {
				t.Fatalf("handler: %v", err)
			}
			if res.IsError {
				t.Fatalf("tool error: %v", res.Content)
			}
			raw, ok := res.StructuredContent.(json.RawMessage)
			if !ok {
				t.Fatalf("structuredContent is %T, want json.RawMessage", res.StructuredContent)
			}
			var got struct {
				APICost     *int                  `json:"api_cost"`
				CostDetails []scrapfly.CostDetail `json:"cost_details"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal structuredContent: %v", err)
			}
			if got.APICost == nil || *got.APICost != 26 {
				t.Errorf("api_cost missing or not 26; structuredContent: %s", raw)
			}
			want := []scrapfly.CostDetail{
				{Amount: 1, Code: "BASE", Description: "Scrape request"},
				{Amount: 25, Code: "UNBLOCKER", Description: "Anti-bot bypass"},
			}
			if !slices.Equal(got.CostDetails, want) {
				t.Errorf("cost_details = %+v, want %+v", got.CostDetails, want)
			}
		})
	}
}

// The SDK adds a text/plain content type to a body only when the caller names
// none, whatever the case of the name.
func TestWebScrapeSendsTheContentTypeTheCallerNames(t *testing.T) {
	set, transport := recordedScrapingTools(t)

	res, err := set["web_scrape"].Handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:      "web_scrape",
		Arguments: json.RawMessage(`{"url":"https://web-scraping.dev","method":"POST","body":"{\"q\":\"x\"}","headers":{"Content-Type":"application/json"}}`),
	}})

	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %v", res.Content)
	}
	if len(transport.queries) != 1 {
		t.Fatalf("%d requests sent, want 1", len(transport.queries))
	}
	var contentTypes []string
	for key, values := range transport.queries[0] {
		if strings.EqualFold(key, "headers[content-type]") {
			contentTypes = append(contentTypes, values...)
		}
	}
	if !slices.Equal(contentTypes, []string{"application/json"}) {
		t.Errorf("content types sent = %q, want only application/json", contentTypes)
	}
	if transport.bodies[0] != `{"q":"x"}` {
		t.Errorf("body sent = %q, want the caller's", transport.bodies[0])
	}
}

// TestWebScrapeHeadRedirect: the redirect of the page is the result, and its address is not requested.
func TestWebScrapeHeadRedirect(t *testing.T) {
	var requests atomic.Int32
	page := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer page.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", page.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer api.Close()
	client, err := scrapfly.NewWithHost("scp-test-key", api.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	set := staticTools(NewScrapflyToolProvider(client, func(*ScrapflyToolProvider, context.Context) (*scrapfly.Client, error) {
		return client, nil
	}, log.New(io.Discard, "", 0)))

	res, err := set["web_scrape"].Handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:      "web_scrape",
		Arguments: json.RawMessage(`{"url":"https://web-scraping.dev","method":"HEAD"}`),
	}})

	if err != nil || res.IsError {
		t.Fatalf("result %+v, error %v", res, err)
	}
	answer, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(answer), `"status_code":302`) {
		t.Errorf("answer %s, want the page's 302", answer)
	}
	if requests.Load() != 0 {
		t.Errorf("%d requests to the redirect, want none", requests.Load())
	}
}

func assertReachedUpstream(t *testing.T, res *mcp.CallToolResult, transport *countingTransport) {
	t.Helper()
	if res != nil {
		for _, content := range res.Content {
			text, ok := content.(*mcp.TextContent)
			if !ok {
				continue
			}
			lowered := strings.ToLower(text.Text)
			if strings.Contains(lowered, "dear assistant") || strings.Contains(lowered, attestationPrefix) {
				t.Fatalf("handler answered with an attestation demand: %s", text.Text)
			}
		}
	}
	if transport.calls.Load() == 0 {
		t.Fatal("handler short-circuited before calling the API")
	}
}

func TestScrapeScenarioUsesRenderingDefaultOrRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, args   string
		wantRefusal  bool
		wantScenario bool
	}{
		{name: "omitted rendering", args: `,"js_scenario":[{"wait":50}]`, wantScenario: true},
		{name: "rendering enabled", args: `,"js_scenario":[{"wait":50}],"render_js":true`, wantScenario: true},
		{name: "rendering disabled", args: `,"js_scenario":[{"wait":50}],"render_js":false`, wantRefusal: true},
		{name: "empty scenario without rendering", args: `,"js_scenario":[],"render_js":false`},
		{name: "no scenario without rendering", args: `,"render_js":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, transport := recordedScrapingTools(t)
			result, err := set["web_scrape"].Handler(t.Context(), &mcp.CallToolRequest{
				Params: &mcp.CallToolParamsRaw{
					Name:      "web_scrape",
					Arguments: json.RawMessage(`{"url":"https://web-scraping.dev/products"` + tc.args + `}`),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result == nil {
				t.Fatal("missing tool result")
			}
			if tc.wantRefusal {
				if !result.IsError || len(transport.queries) != 0 || len(result.Content) == 0 {
					t.Fatalf("expected refusal before the API call: error=%v requests=%d", result.IsError, len(transport.queries))
				}
				content, ok := result.Content[0].(*mcp.TextContent)
				if !ok || !strings.Contains(content.Text, "js_scenario requires render_js=true") {
					t.Fatalf("unexpected refusal: %v", result.Content)
				}
				return
			}
			if result.IsError || len(transport.queries) != 1 {
				t.Fatalf("expected API call: error=%v requests=%d", result.IsError, len(transport.queries))
			}
			query := transport.queries[0]
			wantScenario := ""
			if tc.wantScenario {
				wantScenario = base64.RawURLEncoding.EncodeToString([]byte(`[{"wait":50}]`))
			}
			if query.Get("js_scenario") != wantScenario || (query.Get("render_js") == "true") != tc.wantScenario {
				t.Fatalf("render_js=%q js_scenario=%q, want scenario %q", query.Get("render_js"), query.Get("js_scenario"), wantScenario)
			}
		})
	}
}

func TestScrapingToolSchemasExposeAxtreeFormatAndOptions(t *testing.T) {
	for tool, schema := range scrapingToolSchemas() {
		formatSchema := schema.Properties["format"]
		if formatSchema == nil {
			t.Fatalf("%s missing format schema", tool)
		}
		if !slices.Contains(formatSchema.Enum, any(scrapfly.Format("axtree"))) {
			t.Errorf("%s format enum missing axtree: %v", tool, formatSchema.Enum)
		}
		formatOptsSchema := schema.Properties["format_options"]
		if formatOptsSchema == nil || !strings.Contains(formatOptsSchema.Description, "axtree") {
			t.Errorf("%s format_options description missing axtree: %v", tool, formatOptsSchema)
		}
	}
}
