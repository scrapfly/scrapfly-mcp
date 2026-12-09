package scrapflyprovider

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/browser"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/constants"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/resources"
	"github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly/schemas"
	"github.com/scrapfly/scrapfly-mcp/pkg/tools"
)

type ScrapflyClientGetter func(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error)

type ScrapflyToolProvider struct {
	Client       *scrapfly.Client
	ClientGetter ScrapflyClientGetter
	MCPServer    *mcp.Server // set during RegisterAll(), used for dynamic tool registration (cloud browser)
	logger       *log.Logger

	// InsecureSkipTLSVerify disables TLS verification on the Cloud Browser CDP
	// WebSocket dial. Mirrors the binary's -verify-ssl=false. Default false:
	// verification stays on, so a self-signed or wrong-host endpoint is
	// refused and the api/vault keys on the wss URL stay protected.
	InsecureSkipTLSVerify bool

	// BrowserBasicAuth sends the API key of a Cloud Browser CDP dial in an
	// Authorization: Basic header instead of the api_key query parameter.
	// Mirrors the binary's -browser-basic-auth.
	BrowserBasicAuth bool

	// ExposeAPIKeyTool registers info_api_key, which returns the operator
	// credential. Left off in server-key HTTP mode, where any reachable
	// client would otherwise read the server's key back.
	ExposeAPIKeyTool bool

	// APIHost is the API host the binary was started with (-host, else SCRAPFLY_API_HOST). Tools that call the API
	// outside the SDK client (check_if_blocked's /classify) use it. Empty: SCRAPFLY_API_HOST, then the default host.
	APIHost string

	// pageLoadWait is how long cloud_browser_open, cloud_browser_navigate and browser_unblock wait for the page's load
	// and scripts after navigating.
	pageLoadWait time.Duration
}

// defaultPageLoadWait is the wait for a page's load and scripts after a navigation.
const defaultPageLoadWait = 2 * time.Second

// sessionOwner derives the Cloud Browser session owner for the caller behind
// ctx. Single-key modes (stdio, server-key) resolve to one stable owner, so
// scoping is a no-op; per-request HTTP auth gives each API key its own owner.
// A client-resolution failure returns browser.NoOwner, which matches no stored
// session, so a lookup fails closed rather than reaching another caller's.
func (p *ScrapflyToolProvider) sessionOwner(ctx context.Context) string {
	c, err := p.ClientGetter(p, ctx)
	if err != nil || c == nil {
		return browser.NoOwner
	}
	return browser.OwnerKey(c.APIKey())
}

// if logger is nil, it will use the default logger with opinionated prefix and settings
func NewScrapflyToolProvider(client *scrapfly.Client, clientGetter ScrapflyClientGetter, logger *log.Logger) *ScrapflyToolProvider {
	if logger == nil {
		logger = log.New(os.Stderr, "[ScrapflyToolProvider] ", log.Lmicroseconds|log.Lmsgprefix|log.LstdFlags)
	}
	return &ScrapflyToolProvider{
		Client:       client,
		ClientGetter: clientGetter,
		logger:       logger,
		pageLoadWait: defaultPageLoadWait,
	}
}

// apiRequestTimeout is the deadline of a request to an APIHost, the SDK's own.
const apiRequestTimeout = 160 * time.Second

// ClientSettings are the API host, the Cloud Browser host and the TLS setting the binary was started with. Every
// Scrapfly client the server builds, for its own key or for a caller's, comes from them.
type ClientSettings struct {
	// APIHost is empty for the SDK's default host.
	APIHost string
	// BrowserHost is empty for the SDK's default Cloud Browser host.
	BrowserHost string
	// VerifySSL applies with an APIHost: the default host is always verified.
	VerifySSL bool
	// apiHTTP is the HTTP client every client on APIHost shares, with its connections.
	apiHTTP *http.Client
}

// NewClientSettings returns the settings of the hosts and the TLS setting, with one HTTP client for APIHost.
func NewClientSettings(apiHost, browserHost string, verifySSL bool) ClientSettings {
	settings := ClientSettings{APIHost: apiHost, BrowserHost: browserHost, VerifySSL: verifySSL}
	if apiHost != "" {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if !verifySSL {
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
		settings.apiHTTP = &http.Client{Timeout: apiRequestTimeout, Transport: transport}
	}
	return settings
}

// NewClient returns the client of apiKey on the hosts of the settings.
func (s ClientSettings) NewClient(apiKey string) (*scrapfly.Client, error) {
	var client *scrapfly.Client
	var err error
	if s.APIHost == "" {
		client, err = scrapfly.New(apiKey)
	} else {
		client, err = scrapfly.NewWithHost(apiKey, s.APIHost, s.VerifySSL)
	}
	if err != nil {
		return nil, err
	}
	client.SetHTTPClient(s.apiHTTP)
	if s.BrowserHost != "" {
		client.SetCloudBrowserHost(s.BrowserHost)
	}
	return client, nil
}

func GetDefaultScrapflyClient(p *ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
	// Fall back to the pre-configured client
	if p.Client == nil {
		return nil, fmt.Errorf("client not found")
	}
	return p.Client, nil
}

func (p *ScrapflyToolProvider) SetMCPServer(server *mcp.Server) {
	p.MCPServer = server
}

func (p *ScrapflyToolProvider) ToolSet() tools.HandledToolSet {
	// Only the always-visible "static" tools are returned here. The
	// MCP runtime sends these in tools/list right after handshake.
	// Browser-interaction tools (click, fill, take_snapshot, ...)
	// are in this set too: see the end of staticTools.
	return staticTools(p)
}

// dynamicInteractionTools is the catalog of tools that act on an open
// Cloud Browser session. staticTools publishes them from the start, and
// mountInteractionTools registers them again after cloud_browser_open /
// browser_unblock. Each call to this builder
// returns a FRESH HandledToolSet — handlers close over the provider,
// not over a specific session, so they look up the active session
// via browser.FindSession("") at call time.
func (p *ScrapflyToolProvider) dynamicInteractionTools() tools.HandledToolSet {
	return interactionTools(p)
}

// mountInteractionTools registers the per-session interaction tools
// onto the live *mcp.Server. Idempotent — safe to call after every
// cloud_browser_open even if a session was already open. The MCP
// server's AddTool replaces existing tools with the same name, and
// `notifications/tools/list_changed` fires automatically so connected
// clients refetch.
func (p *ScrapflyToolProvider) mountInteractionTools() {
	if p.MCPServer == nil {
		// During tests or static toolset enumeration there's no live
		// server. The tools simply won't be exposed; the open call
		// still succeeds.
		return
	}
	set := p.dynamicInteractionTools()
	for _, ht := range set {
		p.MCPServer.AddTool(ht.Tool, ht.Handler)
	}
	p.logger.Printf("mounted %d interaction tools on browser open", len(set))
}

func (p *ScrapflyToolProvider) PromptSet() tools.HandledPromptSet {
	return standardPrompts(p)
}

func (p *ScrapflyToolProvider) ResourceSet() tools.HandledResourceSet {
	return standardResources(p)
}

var falseBool = false
var trueBool = true
var standardPermissionsMeta = mcp.Meta{
	"scrapfly/permissions/sufficient": []string{},
	"scrapfly/permissions/required":   []string{"tools:default"},
}

// staticTools — the always-visible tool surface. Returned by
// ToolSet() and registered at MCP server boot via tools/list. These
// don't require a Cloud Browser session: account info, stateless
// scraping, antibot classification, the cheat-sheet prompt, and
// browser-LIFECYCLE tools (open / unblock / close / sessions).
//
// The interaction tools (click, fill, take_snapshot, …) and the
// cloud-browser helpers that operate on an active session are here
// too, added at the end: each answers "no active browser session"
// when none is open.
func staticTools(provider *ScrapflyToolProvider) tools.HandledToolSet {
	HandledTools := tools.NewHandledToolset()
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{ // alias
		Name:        "info_account",
		Title:       "Scrapfly Account Informations",
		Description: "Return the caller's Scrapfly account state: subscription plan, API-credit usage, concurrency limits, quotas. Call when the user asks about their account / billing / quota / remaining credits / plan. Not for scraping content.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Account Informations",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    true,
		},
		Meta: standardPermissionsMeta,
	}, provider.InfoAccount)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "web_scrape",
		Title:       "Scrapfly Advanced Scraping Tool",
		Description: "One-shot fetch of a URL with full control (headers, JS rendering, country, proxy pool, unblocker options). Stateless — returns the response body and metadata, no persistent session. This is the right tool whenever the task is \"get the content/bytes at this URL\": downloading a file, fetching an HTML page, calling a JSON endpoint, grabbing a sitemap. Only switch to `cloud_browser_open` when the task requires multi-step interaction with a page (clicking, form filling, navigating between pages, logging in). Use `scraping_instruction_enhanced` first if you're uncertain which options to set. Prefer `web_get_page` for the common quick-fetch path.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Advanced Scraping Tool",
			DestructiveHint: &trueBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[ScrapeToolInput](),
		Meta:        standardPermissionsMeta,
	}, ScrapingHandlerFor[ScrapeToolInput](provider))
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "web_get_page",
		Title:       "Scrapfly Quick Page Fetch Tool",
		Description: "One-shot fetch of a URL with sane defaults. Stateless. Right choice for simple \"get me the page / the JSON / the file at X\" asks — including plain file downloads where the URL already points at the asset. Falls back to `web_scrape` when you need to tune headers/JS-rendering/proxy; to `cloud_browser_open` when the task needs interaction with the page.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Quick Page Fetch Tool",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    true,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[GetPageToolInput](),
		Meta:        standardPermissionsMeta,
	}, ScrapingHandlerFor[GetPageToolInput](provider))
	// info_api_key returns the operator credential, so it ships only when the
	// transport's caller already holds that key (stdio / per-request HTTP
	// auth), never in server-key HTTP mode.
	if provider.ExposeAPIKeyTool {
		tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
			Name:        "info_api_key",
			Title:       "Scrapfly Account API Key",
			Description: "Reveal the Scrapfly API key this MCP server is authenticated with, so the user can paste it into their own code (SDK snippet, curl, CI secret). The key is a live credential: show it only when the user explicitly asked for their key, and never echo it back in later turns or embed it in generated files that get committed. The other tools already authenticate themselves — you never need this to call `web_scrape`, `screenshot` or `cloud_browser_open`. For plan / credit / quota questions use `info_account` instead.",
			Annotations: &mcp.ToolAnnotations{
				Title:           "Scrapfly Account API Key",
				DestructiveHint: &falseBool,
				IdempotentHint:  true,
				OpenWorldHint:   &falseBool,
				ReadOnlyHint:    true,
			},
			Meta: standardPermissionsMeta,
		}, provider.InfoApiKey)
	}
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "scraping_instruction_enhanced",
		Title:       "Scrapfly Scraping tools instructions // enhanced prompt",
		Description: "Return a concise cheat-sheet of Scrapfly's scraping options (unblocker, render_js, country, proxy pool, extraction) and which of `web_scrape` / `web_get_page` accepts each. Optional — useful on an unfamiliar target so the chosen options are right the first time.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Scraping tools instructions // enhanced prompt",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		Meta: standardPermissionsMeta,
	}, provider.InstructionPrompt)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "screenshot",
		Title:       "Scrapfly Screenshot Tool",
		Description: "One-shot PNG screenshot of a URL. Stateless — loads the page, renders, returns the image. Inputs: `url` (required, must be http:// or https://), `capture` (optional — either 'fullpage' or a CSS selector such as `img[alt='Logo']`). There is NO `selector` parameter — use `capture` for element-cropped shots.\n\nWhen to use this vs `cloud_browser_open` + `cloud_browser_screenshot`:\n  • Use `screenshot` only for truly stateless captures (\"give me a screenshot of <url>\") where the user does not need to see a live browser panel and will not follow up with more actions on the same page.\n  • Prefer `cloud_browser_open` + `cloud_browser_screenshot` whenever the user asks to \"go to\", \"open\", or \"visit\" a site, or mentions seeing a logo/element/feature on the page — even if the request looks like a single-screenshot task. That path opens the live browser panel the user watches, and the screenshot is element-cropped via CDP with proper scroll-into-view handling. The LLM-facing conversation UI is built around seeing the browser session.\n  • If a session is already active, never fall back to this one-shot tool; continue inside the session with `cloud_browser_screenshot` / `take_screenshot`.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Screenshot Tool",
			DestructiveHint: &trueBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScreenshotToolInputSchema[ScreenshotToolInput](),
		Meta:        standardPermissionsMeta,
	}, provider.Screenshot)

	// Cloud Browser tools
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "check_if_blocked",
		Title:       "Antibot Block Detector",
		Description: "Given a scrape result (URL + status + headers + body), decide if it is actually a block page. Runs the Scrapfly classification API which detects the major anti-bot products (Cloudflare, DataDome, PerimeterX, Akamai, Kasada, Imperva, AWS WAF, F5 Shape, and more). Returns `is_blocked` and, when known, the matching `antibot` vendor. Costs 1 API credit per call. Run after a `web_scrape` / `web_get_page` whenever the response looks suspicious — a 200 with empty/tiny body, unexpected challenge markup — before feeding the content back to the user. If blocked, retry via `browser_unblock`.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Antibot Block Detector",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CheckIfBlockedInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CheckIfBlocked)

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:  "cloud_browser_open",
		Title: "Scrapfly Cloud Browser — Open Session",
		Description: "Start a stateful real-browser session at a URL. Use this when the task requires *interaction* with a page — the user said \"open\", \"go to\", \"navigate to\", \"log in\", or the work needs clicking, form filling, or multi-step navigation. Returns the initial accessibility snapshot plus the page's registered WebMCP tools.\n\n" +
			"Do NOT use this for a plain \"download <url>\" or \"fetch <url>\" where the URL already points at the asset and no interaction is needed — use `web_get_page` (simple) or `web_scrape` (with options) instead. Those are cheaper and faster.\n\n" +
			"Once a session is open, the FULL set of CDP-backed interaction tools is available and operates on this session implicitly (no session_id in the calls):\n" +
			"  • Reading: `take_snapshot` (accessibility tree + uids), `take_screenshot` (PNG), `get_page_url`, `evaluate_script` (read-only JS).\n" +
			"  • Input: `click`, `fill`, `type_text`, `hover`, `press_key`, `scroll`, `drag`, `select_option`.\n" +
			"  • Page-author API: `list_webmcp_tools`, `call_webmcp_tool` — prefer these when the page exposes a matching tool; they are the author's declared programmatic API and survive DOM refactors.\n" +
			"  • Navigation in the same session: `cloud_browser_navigate`. Session management: `cloud_browser_sessions`, `cloud_browser_close` (only on explicit user request), `cloud_browser_downloads`, `cloud_browser_performance`.\n\n" +
			"If the opened page shows a challenge/captcha, close and retry with `browser_unblock`.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Open Session",
			DestructiveHint: &trueBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineCloudBrowserToolInputSchema[CloudBrowserOpenInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserOpen)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_close",
		Title:       "Scrapfly Cloud Browser — Close Session",
		Description: "Close the cloud-browser session and release its resources. Call this ONLY when the user explicitly asks to end / close / stop / \"we're done\". When a task finishes normally, leave the session open — the user has a dedicated UI control for closing and may keep going in a follow-up turn.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Close Session",
			DestructiveHint: &trueBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserCloseInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserClose)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_sessions",
		Title:       "Scrapfly Cloud Browser — List Sessions",
		Description: "List active cloud-browser sessions for this user with their URLs, registered WebMCP tools, and expiry. Useful when you lost track of what's open, or to decide between reusing an existing session and opening a fresh one.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — List Sessions",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		Meta: standardPermissionsMeta,
	}, provider.CloudBrowserSessions)
	// WebMCP meta-tools (list_webmcp_tools / call_webmcp_tool) are
	// always reachable. They no-op when no browser session is open
	// AND let the model reach page-registered tools even when the MCP
	// client (e.g. adk-python) doesn't refetch tools/list on
	// notifications/tools/list_changed.
	addWebMCPMetaTools(HandledTools, provider)

	// Interaction tools (click, fill, take_snapshot, take_screenshot,
	// cloud_browser_navigate, cloud_browser_downloads, …) are also
	// part of the always-visible static surface. We tried registering
	// them dynamically only after cloud_browser_open succeeds, but
	// both ADK-Python (mcp_toolset) and ADK-Go (mcptoolset) resolve
	// tools ONCE per LLM exchange — which means a multi-step turn
	// like "open → click" can't dispatch the click because the
	// resolved tool list is from before the open. Each interaction
	// tool's handler errors gracefully ("no active browser session")
	// when called without a session, so always-on registration is
	// safe, and closing a session leaves them published.
	for name, ht := range interactionTools(provider) {
		HandledTools[name] = ht
	}

	// Credential vault family. Always visible: a vault is created and filled
	// before any session exists, and the session only names it.
	for name, ht := range cloudBrowserVaultTools(provider) {
		HandledTools[name] = ht
	}

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "browser_unblock",
		Title:       "Open Browser with Anti-Bot Bypass",
		Description: "Same as `cloud_browser_open` but runs the URL through Scrapfly's anti-bot bypass first (Cloudflare, DataDome, PerimeterX, Akamai, etc.). Use when a plain `cloud_browser_open` landed on a challenge/captcha page, or when you already know the target is anti-bot protected. On success you get a stateful browser session with the same full action set available (`take_snapshot`, `click`, `fill`, `call_webmcp_tool`, …) — pick the right follow-up exactly as you would after `cloud_browser_open`.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Open Browser with Anti-Bot Bypass",
			DestructiveHint: &falseBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[BrowserUnblockInput](),
		Meta:        standardPermissionsMeta,
	}, provider.BrowserUnblock)
	return HandledTools
}

// interactionTools — the tools that act on an open Cloud Browser
// session. staticTools publishes them from the start; each handler
// does a browser.FindSession("") guard, so a call with no session
// open returns a clean error.
//
// Includes: cloud_browser_navigate / _screenshot / _eval / _performance
// / _downloads (the older "cloud_browser_*" surface), the flat
// interaction tools (click / fill / type_text / hover / press_key /
// scroll / select_option / drag / take_snapshot / take_screenshot /
// get_page_url / evaluate_script), and the WebMCP meta-tools
// (list_webmcp_tools / call_webmcp_tool).
func interactionTools(provider *ScrapflyToolProvider) tools.HandledToolSet {
	HandledTools := tools.NewHandledToolset()

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_navigate",
		Title:       "Scrapfly Cloud Browser — Navigate",
		Description: "Navigate the active cloud-browser session to a new URL. Re-uses the same browser (cookies, storage, session state preserved) and refreshes the WebMCP tool list because page-registered tools are scoped to the current document. Returns a fresh snapshot. Use this instead of opening a new session when you want to stay signed in or keep context across URLs.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Navigate",
			DestructiveHint: &falseBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserNavigateInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserNavigate)

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_screenshot",
		Title:       "Scrapfly Cloud Browser — Screenshot",
		Description: "PNG of the active cloud-browser session. Optional `selector` is a CSS selector (e.g. `img[alt='Scrapfly Logo']`, `#header`, `.logo img`) — NOT a uid from `take_snapshot`. Without `selector`, captures the full viewport (or full page if `full_page: true`). For element-level shots where you only have a uid, prefer `take_screenshot` after `scroll`-ing the element into view; `take_screenshot` is the newer flat-API equivalent and is preferred in general.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Screenshot",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserScreenshotInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserScreenshot)

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_eval",
		Title:       "Scrapfly Cloud Browser — Evaluate JavaScript",
		Description: "Run JavaScript in the active cloud-browser session and return its value. Equivalent to `evaluate_script`; prefer `evaluate_script` in new code. Reads only — do NOT use for clicking/filling.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Evaluate JavaScript",
			DestructiveHint: &trueBool,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
			ReadOnlyHint:    false,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserEvalInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserEval)

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_performance",
		Title:       "Scrapfly Cloud Browser — PageSpeed Lab Run",
		Description: "PageSpeed Insights-style lab run: cold-cache reload with mobile throttling (Moto G4 + slow 4G + 4× CPU) by default, or desktop wired. Returns Core Web Vitals (LCP, FCP, CLS, TTFB, INP), Speed Index, Total Blocking Time, Time To Interactive, resource waterfall with render-blocking detection, diagnostics (DOM nodes, main-thread ms, total byte weight), Lighthouse-style performance score (0-100), and Good/Needs-Improvement/Poor ratings per PSI thresholds. Use after cloud_browser_open. Inputs: preset ('mobile'|'desktop'), timeout_ms (max 30000).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Performance Metrics",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserPerformanceInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserPerformance)

	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "cloud_browser_downloads",
		Title:       "Scrapfly Cloud Browser — Downloads",
		Description: "Inspect files that have been downloaded during the current browser session (e.g. after clicking a link that triggered a download, or submitting a form that returned an attachment). Without `filename`, returns metadata for every captured download. With `filename`, returns the file's bytes base64-encoded. Only relevant when a download was triggered inside the session — for fetching a file whose URL you already know, use `web_get_page` / `web_scrape` instead.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Cloud Browser — Downloads",
			DestructiveHint: &falseBool,
			IdempotentHint:  true,
			OpenWorldHint:   &falseBool,
			ReadOnlyHint:    true,
		},
		InputSchema: schemas.MustRefineScrapingToolInputSchema[CloudBrowserDownloadsInput](),
		Meta:        standardPermissionsMeta,
	}, provider.CloudBrowserDownloads)

	// Alerting tool family — read tools (list/get/count-active/metric-families/
	// series/preview) are unconditional; mutating tools (create/update/delete/
	// snooze/unsnooze/test) gate behind confirm=true so the model can preview
	// the rendered payload before committing.
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_list",
		Title:       "Scrapfly Alerts — List",
		Description: "List the alert definitions of the API key's project. Optional filters: state (ok|pending|triggered|recovering|no_data|snoozed), metric_id. Returns the full Alert rows so the model can reason about state and notification config.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — List",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertList)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_get",
		Title:       "Scrapfly Alerts — Get",
		Description: "Fetch one alert definition by UUID: full rule config plus lifecycle state, snooze status, last-eval and last-notification timestamps, and notify channels. Use it to answer \"why is this alert quiet / why did it fire\" before editing.\n\nUse `alert_list` when you do not have the UUID yet, and `alert_series` when the question is about the metric's history rather than the rule's current configuration.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Get",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertGet)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_count_active",
		Title:       "Scrapfly Alerts — Count Active",
		Description: "Return the count of alerts in actively-firing states (triggered, pending, recovering). Excludes snoozed/ok/no_data. It counts the API key's project. Backs sidebar badges — sub-millisecond.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Count Active",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertCountActive)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_metric_families",
		Title:       "Scrapfly Alerts — Metric Families",
		Description: "Discover which metrics can be alerted on. ALWAYS call this BEFORE alert_create so you pick a valid metric_id and supply only allowed_dimensions. Returns 20+ families across products (extraction, scheduler, scrape, …) with their units, default sustained windows, and source tables.\n\nAFTER this returns: do NOT stop and summarize for the user. The user's intent is to CONFIGURE an alert — your next required step is alert_preview using the metric_id, comparator, threshold, and sustained_minutes you derived from the user's request and (optionally) monitoring_get_metrics baseline. Only stop when you have a previewed-then-created (or previewed-then-dry-run-create) result to show.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Metric Families",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertMetricFamilies)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_series",
		Title:       "Scrapfly Alerts — Series",
		Description: "Fetch the metric time series + state-change transitions for one alert. range_minutes is the lookback (default 240=4h, max 10080=7d). Out-of-bound values are clamped server-side.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Series",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertSeries)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_preview",
		Title:       "Scrapfly Alerts — Preview",
		Description: "REQUIRED step between alert_metric_families and alert_create when configuring a new alert. Run a hypothetical alert rule against historical data and return 'would-have-fired' markers WITHOUT persisting anything. Use this to validate that a proposed threshold isn't too noisy / too quiet.\n\nAFTER this returns: do NOT stop. If the would-have-fired count over the lookback window is reasonable (typically 0-3 fires over 24h for a normal-noise rule), proceed to alert_create. If it fires too often (>10/24h) or never (0/24h), adjust threshold and re-preview. Only stop the agent loop after alert_create has been called (dry-run is acceptable as a final answer awaiting user confirm).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Preview",
			DestructiveHint: &falseBool,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertPreview)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:  "alert_create",
		Title: "Scrapfly Alerts — Create",
		Description: "Create a new alert. Two-step: call without confirm=true first to see the rendered request body, then re-call with confirm=true to commit. " +
			"\n\nPROJECT BINDING — IMPORTANT:" +
			"\n  Leave project_uuid EMPTY: the alert binds to the project of the API key, the only project a key creates in. " +
			"An alert for another project needs that project's API key: naming another project here returns ERR::ALERT::PROJECT_NOT_FOUND. " +
			"Do NOT pass the value of info_account.account.account_id as project_uuid — that's the account ID, not the project ID, and the server returns ERR::ALERT::PROJECT_NOT_FOUND when they don't match." +
			"\n\nRECOMMENDED WORKFLOW for picking a data-driven threshold:" +
			"\n  1. alert_metric_families → pick a valid metric_id whose unit + product match what you measured" +
			"\n  2. alert_preview with your chosen comparator/threshold/sustained_minutes" +
			"\n     → confirm the rule would have fired ~0-2 times over the last 24h baseline (not too noisy, not silent)" +
			"\n  3. alert_create (this tool) WITHOUT confirm first to show the user the rendered payload, then re-call with confirm=true to commit" +
			"\n\nmetric_id and metric_dimensions must come from alert_metric_families — never invent these.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Create",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertCreate)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_update",
		Title:       "Scrapfly Alerts — Update",
		Description: "Partially update an alert. Only non-nil fields are applied. Server auto-snoozes for sustained_minutes after every edit to prevent notification storms during tuning. Two-step: omit confirm to see the patch payload, set confirm=true to commit.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Update",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertUpdate)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_delete",
		Title:       "Scrapfly Alerts — Delete",
		Description: "Permanently remove an alert definition and its evaluation history. Cannot be undone. Two-step: omit confirm to see what would be deleted, set confirm=true to commit.\n\nOnly for rules the user wants gone for good. To stop notifications while keeping the rule, use `alert_update` with enabled=false (indefinite) or `alert_snooze` (auto-resumes). Read the rule with `alert_get` first so the confirmation shows the user what they are dropping.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Delete",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertDelete)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_snooze",
		Title:       "Scrapfly Alerts — Snooze",
		Description: "Mute an alert's notifications either for a fixed window (minutes) or until the next OK transition (until_resolved=true). Exactly one of minutes / until_resolved must be set. The rule keeps evaluating and keeps tracking state — only delivery is suppressed. Two-step confirmation.\n\nRight tool for \"we know, we're fixing it, stop paging us\". For an indefinite pause use `alert_update` enabled=false; to drop the rule entirely use `alert_delete`. Reverse with `alert_unsnooze`.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Snooze",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertSnooze)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_unsnooze",
		Title:       "Scrapfly Alerts — Unsnooze",
		Description: "Clear an active snooze so the alert resumes notification delivery on the next eval tick. Safe to call on an un-snoozed alert — it is a no-op. Two-step confirmation.\n\nThis only lifts a snooze; it does NOT re-enable a rule turned off with `alert_update` enabled=false. If the alert is still silent afterwards, check `alert_get` for enabled=false. Note `alert_update` auto-snoozes for sustained_minutes after every edit, so a rule that just got tuned may need this to speak up immediately.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Unsnooze",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  true,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertUnsnooze)
	tools.MustAddToolToToolset(HandledTools, &mcp.Tool{
		Name:        "alert_test",
		Title:       "Scrapfly Alerts — Test Notify",
		Description: "Send a one-shot test notification to every configured channel WITHOUT touching alert state. Useful for validating webhook URLs and email addresses end-to-end. Two-step confirmation since this DOES dispatch real messages.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Scrapfly Alerts — Test Notify",
			DestructiveHint: &trueBool,
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			OpenWorldHint:   &trueBool,
		},
		Meta: standardPermissionsMeta,
	}, provider.AlertTest)

	// Flat interaction tools (click, fill, type_text, hover, press_key,
	// scroll, select_option, drag, take_snapshot, take_screenshot,
	// get_page_url, evaluate_script) + WebMCP meta-tools
	// (list_webmcp_tools, call_webmcp_tool). Defined in
	// tools_browser_static.go but exposed dynamically through this
	// function — the file name is historical.
	for name, ht := range browserInteractionTools(provider) {
		HandledTools[name] = ht
	}

	return HandledTools
}

func standardPrompts(_ *ScrapflyToolProvider) tools.HandledPromptSet {
	if constants.DisableProviderPrompts {
		return tools.NewHandledPromptSet()
	}
	HandledPrompts := tools.NewHandledPromptSet()
	tools.AddPromptToPromptSet(HandledPrompts, PromptsList[0], RecommendedSystemPrompt)
	tools.AddPromptToPromptSet(HandledPrompts, PromptsList[1], CompositePrompt)
	return HandledPrompts
}

var PromptsList = []*mcp.Prompt{
	{
		Name: "system_prompt",
		//Title:       "Scrapfly Scraping tools Recommended System Prompt",
		Description: "System prompt standard exemple for your no code scraper agent",
	},
	{
		Name: "composite_prompt",
		//Title:       "Scrapfly Scraping tools Composite Prompt builder",
		Description: "Composite prompt standard exemple for your no code scraper agent, combine system prompt and user prompt",
		Arguments:   []*mcp.PromptArgument{{Name: "user_prompt", Description: "User prompt"}},
	},
}

var ResourcesList = []*mcp.Resource{
	{
		Name:        "web_scraping_openapi_specification",
		MIMEType:    "text/plain",
		URI:         "embedded:web_scraping_api",
		Description: "Scraping API specification for Scrapfly as last resort reference",
		Annotations: &mcp.Annotations{
			Audience: []mcp.Role{"user"},
			Priority: 0.0,
		},
	},
	{
		Name:        "scraping_instruction_enhanced",
		MIMEType:    "text/plain",
		URI:         "embedded:scraping_instruction_enhanced",
		Description: "Scraping instruction / enhanced prompt for scraping tools",
		Annotations: &mcp.Annotations{
			Audience: []mcp.Role{"assistant"},
			Priority: 1.0,
		},
	},
}

func standardResources(_ *ScrapflyToolProvider) tools.HandledResourceSet {
	HandledResources := tools.NewHandledResourceSet()
	if constants.DisableProviderResources {
		return HandledResources
	}
	tools.AddResourceToResourceSet(HandledResources, ResourcesList[0], resources.EmbeddedResourceHandler)
	tools.AddResourceToResourceSet(HandledResources, ResourcesList[1], resources.EmbeddedResourceHandler)
	return HandledResources
}
