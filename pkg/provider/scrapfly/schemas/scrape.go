package schemas

import (
	"encoding/json"
	"log"
	"reflect"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/scrapfly/go-scrapfly"
	js_scenario "github.com/scrapfly/go-scrapfly/scenario"
)

type screenshotTarget string

const (
	screenshotTargetFullpage screenshotTarget = "fullpage"
	screenshotTargetSelector screenshotTarget = "selector"
)

type screenshotParams struct {
	Name        string           `json:"name"`
	Target      screenshotTarget `json:"target"`
	CSSSelector string           `json:"css_selector,omitempty"`
}

type cookie struct {
	Name    string `json:"name" jsonschema:"The name of the cookie."`
	Value   string `json:"value" jsonschema:"The value of the cookie."`
	Domain  string `json:"domain,omitempty" jsonschema:"The domain of the cookie."`
	Path    string `json:"path,omitempty" jsonschema:"The path of the cookie."`
	Expires int    `json:"expires,omitempty" jsonschema:"The expiration date of the cookie."`
	MaxAge  int    `json:"max_age,omitempty" jsonschema:"The maximum age of the cookie in seconds."`
}

func Ptr[T any](v T) *T {
	return &v
}

func SchemaFor[T any]() *jsonschema.Schema {
	var v T
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{})
	if err != nil {
		log.Fatalf("Failed to make schema for %T: %v", v, err)
	}
	// Sanitise the whole tree: strip empty-string entries from any
	// enum. Some go-scrapfly types declare an empty-string sentinel
	// for "not set" (e.g. ExtractionModelNone = ""); `jsonschema.For`
	// reflects it into the schema's Enum list, which downstream JSON
	// Schema consumers such as Google Gemini reject ("enum[N]: cannot
	// be empty"). Do this at the root `SchemaFor` so every tool
	// benefits, regardless of which Make*Schema helpers touch the
	// property afterwards.
	stripEmptyStringEnums(schema)
	return schema
}

// stripEmptyStringEnums walks a jsonschema.Schema tree and removes
// any "empty-stringy" entries from Enum lists. Handles Properties,
// Items, and nested composite schemas (AllOf/AnyOf/OneOf/Not).
//
// Why "stringy" (reflect-based) and not a `v.(string)` type assertion:
// go-scrapfly enums are *typed* strings (e.g. `type ExtractionModel
// string`), so the empty-sentinel `ExtractionModelNone = ""` arrives
// here as `scrapfly.ExtractionModel("")` — a `v.(string)` cast on it
// returns ok=false and the empty value sneaks through. Fall back to
// reflect.Kind == String to catch every string-shaped value.
func stripEmptyStringEnums(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if len(s.Enum) > 0 {
		filtered := make([]any, 0, len(s.Enum))
		for _, v := range s.Enum {
			if v == nil {
				continue
			}
			rv := reflect.ValueOf(v)
			if rv.Kind() == reflect.String && rv.String() == "" {
				continue
			}
			filtered = append(filtered, v)
		}
		s.Enum = filtered
	}
	for _, child := range s.Properties {
		stripEmptyStringEnums(child)
	}
	stripEmptyStringEnums(s.Items)
	for _, child := range s.AllOf {
		stripEmptyStringEnums(child)
	}
	for _, child := range s.AnyOf {
		stripEmptyStringEnums(child)
	}
	for _, child := range s.OneOf {
		stripEmptyStringEnums(child)
	}
	stripEmptyStringEnums(s.Not)
}

func MakeCapturePageSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Capture Page",
		Type:        "boolean",
		Description: "If true, also capture the page as a screenshot.",
		Default:     json.RawMessage(`false`),
	}
}

func MakeCookiesSchema() *jsonschema.Schema {
	schema := SchemaFor[[]cookie]()
	schema.Title = "Cookies"
	schema.Description = "Cookies to send with the request."
	schema.Default = json.RawMessage(`[]`)
	return schema
}

func MakeScreenshotsSchema() *jsonschema.Schema {
	schema := SchemaFor[[]screenshotParams]()
	schema.Title = "Screenshots"
	schema.Items.Properties["target"] = &jsonschema.Schema{
		Type: "string",
		Enum: []any{string(screenshotTargetFullpage), string(screenshotTargetSelector)},
	}
	schema.Description = "Screenshots with target (fullpage, selector). Example: [{ 'name': 'my_screenshot', 'target': 'fullpage' }, { 'name': 'my_screenshot2', 'target': 'selector', 'css_selector': '#price' }]"
	schema.Default = json.RawMessage(`[]`)
	return schema
}

// `unblocker` is the only name presented to callers. Neither it nor its `asp`
// alias declares a schema Default: the go-sdk applies schema defaults before
// unmarshal, so a default on either name would land in every call where the
// caller omitted it, both pointers would always be non-nil, and the
// presence-based precedence in ResolveUnblocker would be destroyed. The
// effective default (enabled) lives in that resolver instead.
func MakeUnblockerSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Unblocker",
		Type:        "boolean",
		Description: "Enable the Unblocker: anti-bot bypass for WAF challenges, bot checks and CAPTCHAs. Enabled when omitted.",
	}
}

// Deprecated alias of `unblocker`, declared permanently. The scraping input
// schemas are closed (additionalProperties: false), so removing the property
// is a hard call rejection for every pinned client still sending it.
func MakeDeprecatedASPSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Unblocker, former name asp (deprecated)",
		Type:        "boolean",
		Description: "Deprecated alias of `unblocker`, accepted for backward compatibility. Prefer `unblocker`. Supplied explicitly, it takes precedence over `unblocker`.",
	}
}

func MakeRetrySchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Retry",
		Type:        "boolean",
		Description: "If false, disable automatic retry on transient errors.",
		Default:     json.RawMessage(`true`),
	}
}

func MakeLangSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Language",
		Type:        "array",
		Description: "Languages to use for the request (Accept-Language header). Empty for auto-detection/Proxy Location alignment",
		Items: &jsonschema.Schema{
			Type: "string",
		},
		Default: json.RawMessage(`[]`),
	}
}

func MakeRenderJSSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Render JavaScript",
		Type:        "boolean",
		Description: "Enable JavaScript rendering with a headless browser. Required for a JavaScript scenario.",
		Default:     json.RawMessage(`true`),
	}
}

func MakeRenderingWaitSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Rendering Wait",
		Type:        "integer",
		Description: "Wait for this number of milliseconds before returning the response.",
	}
}

func MakeUrlSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Target URL",
		Type:        "string",
		Format:      "uri",
		Description: "The target URL to scrape.",
		Pattern:     "^https?://.*$",
	}
}

func MakeHeadersSchema() *jsonschema.Schema {
	schema := SchemaFor[map[string]string]()
	schema.Title = "HTTP Headers"
	schema.Description = "HTTP headers to send."
	schema.Default = json.RawMessage(`{}`)
	return schema
}

// countryPattern is the country selection the Web Scraping and Screenshot APIs take: empty, or comma-separated
// entries, each an ISO 3166-1 alpha-2 code, an exclusion (-us) or a weighted code (us:1 to us:127, us:+2, us:01).
const countryPattern = `^$|^(-?[a-zA-Z]{2}|[a-zA-Z]{2}:\+?0*(12[0-7]|1[01][0-9]|[1-9][0-9]?))(,(-?[a-zA-Z]{2}|[a-zA-Z]{2}:\+?0*(12[0-7]|1[01][0-9]|[1-9][0-9]?)))*$`

func MakeCountrySchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Proxy Country",
		Type:        "string",
		Description: "The proxy country: an ISO 3166-1 alpha-2 code (us), a comma-separated list to draw from (us,ca), or exclusions (-us: any country of the pool but those).",
		Pattern:     countryPattern,
		Default:     json.RawMessage(`""`),
	}
}

// MakeCloudBrowserCountrySchema is the proxy country of a Cloud Browser session: one ISO 3166-1 alpha-2 code.
func MakeCloudBrowserCountrySchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Title:       "Proxy Country",
		Type:        "string",
		Format:      "iso-3166-1-alpha-2",
		Description: "The proxy country of the session: one ISO 3166-1 alpha-2 code (us). A session takes a single country, never a list or an exclusion.",
		Pattern:     "^([a-zA-Z]{2}|)$",
		Default:     json.RawMessage(`""`),
	}
}

func MakeExtractionModelSchema() *jsonschema.Schema {
	// SchemaFor's tree walk also strips empty enums for us; doing
	// it here too keeps the override path self-contained.
	//
	// We deliberately do NOT set a Default of `""`: with the empty
	// sentinel removed from Enum, jsonschema-go's
	// ValidateDefaults=true would reject the resolved schema at
	// registration time and tank the entire tool. "Not set" is
	// expressed by the Go struct's `omitempty` JSON tag instead.
	s := &jsonschema.Schema{
		Title:       "Extraction Model",
		Type:        "string",
		Enum:        scrapfly.GetAnyEnumFor[scrapfly.ExtractionModel](),
		Description: "The extraction model to use for the offloaded extraction. Exclusive with extraction_template and extraction_prompt.",
	}
	stripEmptyStringEnums(s)
	return s
}

// Pools that set the Unblocker themselves: basic runs datacenter proxies
// without it, unblocker and unblocker_ultra residential proxies with it, and
// auto lets the API pick the pool from the target's profile. ResolveProxyPool
// handles them; MakeProxyPoolSchema does not offer them.
const (
	ProxyPoolBasic          = "basic"
	ProxyPoolUnblocker      = "unblocker"
	ProxyPoolUnblockerUltra = "unblocker_ultra"
	ProxyPoolAuto           = "auto"
	// ProxyPoolTor is the Tor network pool.
	ProxyPoolTor = "public_tor_pool"
)

// publicProxyPools are the datacenter and residential pools. Spelled out
// rather than read from go-scrapfly, whose enum holds more pools than the
// tools offer.
var publicProxyPools = []any{"public_datacenter_pool", "public_residential_pool"}

// IsNewProxyPool reports whether pool is one of the four pools that set the
// Unblocker themselves, rather than a pool that takes it from asp.
func IsNewProxyPool(pool string) bool {
	switch pool {
	case ProxyPoolBasic, ProxyPoolUnblocker, ProxyPoolUnblockerUltra, ProxyPoolAuto:
		return true
	}
	return false
}

// MakeProxyPoolSchema is the scraping tools' proxy_pool: the datacenter,
// residential and Tor pools.
//
// No `Default:` here: ApplyDefaults would bake the literal into every call
// where the field was omitted. Without a pool the call sends none, and the
// API picks its default.
func MakeProxyPoolSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Enum:        append(slices.Clone(publicProxyPools), ProxyPoolTor),
		Description: "The proxy pool to use: public_datacenter_pool, public_residential_pool, or public_tor_pool for the Tor network (.onion). When omitted, the API picks its default.",
	}
}

// cloudBrowserProxyPools are the short names the Cloud Browser documents, the
// Tor pool, then the public pool names it accepts too.
var cloudBrowserProxyPools = append([]any{"datacenter", "residential", ProxyPoolTor}, publicProxyPools...)

// MakeCloudBrowserProxyPoolSchema keeps cloud_browser_open on the Cloud
// Browser's own pool names.
//
// No `Default:` here. ApplyDefaults bakes the literal into every tool
// call where the field was not explicitly provided. When omitted, the
// SDK's `if config.ProxyPool != ""` guard in CloudBrowser() simply does
// not append the query param, so the API picks its own default.
func MakeCloudBrowserProxyPoolSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Enum:        cloudBrowserProxyPools,
		Description: "The proxy pool to use: datacenter or residential. When omitted, the API picks its default.",
	}
}

func MakeFormatSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Enum:        scrapfly.GetAnyEnumFor[scrapfly.Format](),
		Default:     json.RawMessage(`"markdown"`),
		Description: "The desired output format for the content. Supports clean_html, markdown, axtree, text, and json",
	}
}

func MakeMethodSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Enum:        scrapfly.GetAnyEnumFor[scrapfly.HttpMethod](),
		Default:     json.RawMessage(`"GET"`),
		Description: "The HTTP method to use for the request.",
	}
}
func MakeFormatOptionsSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "array",
		Description: "Additional options (available for markdown, axtree, and text formats)",
		Items: &jsonschema.Schema{
			Type: "string",
			Enum: scrapfly.GetAnyEnumFor[scrapfly.FormatOption](),
		},
		Default: json.RawMessage(`[]`),
	}
}

func MakeScreenshotFlagsSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "array",
		Description: "Screenshot flags to use for the screenshot.",
		Items: &jsonschema.Schema{
			Type: "string",
			Enum: scrapfly.GetAnyEnumFor[scrapfly.ScreenshotFlag](),
		},
		Default: json.RawMessage(`[]`),
	}
}

func MustRefineScrapingToolInputSchema[T any]() *jsonschema.Schema {

	schema := SchemaFor[T]()

	// Refine each property in-place ONLY when the input struct actually
	// declares it. Previously these were all unconditional, which leaked
	// scrape-tool-only fields (extraction_model, format, etc.) into every
	// cloud_browser_* tool's schema and confused LLMs into supplying them.
	// Gating on `_, ok := schema.Properties[key]` keeps each tool's schema
	// scoped to what its Go input struct actually exposes.
	refine := func(key string, builder func() *jsonschema.Schema) {
		if _, ok := schema.Properties[key]; ok {
			schema.Properties[key] = builder()
		}
	}
	refine("url", MakeUrlSchema)
	refine("country", MakeCountrySchema)
	refine("format", MakeFormatSchema)
	refine("format_options", MakeFormatOptionsSchema)
	refine("proxy_pool", MakeProxyPoolSchema)
	refine("rendering_wait", MakeRenderingWaitSchema)
	refine("extraction_model", MakeExtractionModelSchema)

	// if capture_page is in the schema, its GetPageToolInput so add the property
	if _, ok := schema.Properties["capture_page"]; ok {
		schema.Properties["capture_page"] = MakeCapturePageSchema()
		schema.Properties["capture_flags"] = MakeScreenshotFlagsSchema()
	}

	// js_scenario is the ScrapeToolInput discriminator: it is the only
	// scraping input that declares it, and it is not a rename candidate.
	// Keying this block on a property that is being renamed would drop every
	// refinement below the moment the name moves.
	if _, ok := schema.Properties["js_scenario"]; ok {
		// Both names go through `refine`: a schema property the input struct no
		// longer backs would validate and then bind to nothing, and an
		// unconditional assignment here makes the closed-schema tests on `asp`
		// pass whatever the struct says.
		refine("unblocker", MakeUnblockerSchema)
		refine("asp", MakeDeprecatedASPSchema)
		schema.Properties["retry"] = MakeRetrySchema()
		schema.Properties["lang"] = MakeLangSchema()
		schema.Properties["render_js"] = MakeRenderJSSchema()
		schema.Properties["cookies"] = MakeCookiesSchema()
		schema.Properties["screenshots"] = MakeScreenshotsSchema()
		schema.Properties["screenshot_flags"] = MakeScreenshotFlagsSchema()
		schema.Properties["headers"] = MakeHeadersSchema()
		schema.Properties["js_scenario"] = js_scenario.JsScenarioSchemaFlattened
		schema.Properties["method"] = MakeMethodSchema()
	}

	return schema
}

// MustRefineCloudBrowserToolInputSchema refines like the scraping tools, then
// puts proxy_pool back on the Cloud Browser pool names and country on one code.
func MustRefineCloudBrowserToolInputSchema[T any]() *jsonschema.Schema {
	schema := MustRefineScrapingToolInputSchema[T]()
	if _, ok := schema.Properties["proxy_pool"]; ok {
		schema.Properties["proxy_pool"] = MakeCloudBrowserProxyPoolSchema()
	}
	if _, ok := schema.Properties["country"]; ok {
		schema.Properties["country"] = MakeCloudBrowserCountrySchema()
	}
	return schema
}
