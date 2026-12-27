# Changelog

## Unreleased

### Changed

- Built on go-scrapfly v1.12.2, up from v1.12.1.

### Fixed

- `web_scrape` follows the redirect of an `http://` `-host` to the same address in `https://` again. Any other
  redirect of the host is returned: give `-host` the final URL.

## 1.8.1

### Changed

- Built on go-scrapfly v1.12.1, up from v1.11.0.

### Fixed

- `web_scrape` with the method `HEAD` returns the redirect of the page instead of following it: its `status_code` is the
  page's 3xx.

## 1.8.0

### Added

- `-browser-basic-auth` (env `SCRAPFLY_BROWSER_BASIC_AUTH`): `cloud_browser_open` and `browser_unblock` connect to the
  Cloud Browser with the API key in an `Authorization: Basic` header instead of the `api_key` query parameter.

### Changed

- Built on go-scrapfly v1.11.0, up from v1.10.0.

### Fixed

- The browser performance tool measures its lab metrics from the page's first request: requests sent before the
  navigation are left out, and the hops of a redirect count as one request whose TTFB starts at its last hop.
- The browser performance tool places the first contentful paint and long tasks the page itself observed on the same
  clock as the requests when the protocol reports none.
- The browser performance tool waits at least 5 seconds after the navigation and 5 seconds after the first LCP
  candidate before it reads the metrics.

## 1.7.1

### Changed

- The scrape tools' JavaScript scenario reference states the cost of a
  `solve_captcha` step as 5 to 88 API credits per captcha, depending on its type
  and your plan.
- cdproto v0.161.1: the browser performance tool reads the protocol's
  monotonic and epoch timestamps as seconds, and places each request's events
  on one clock.

## 1.7.0

### Added

- The `axtree` format, a compact outline of the page's accessibility tree, in the
  `format` of the scrape tools and the crawler's content formats, in their schemas
  and in the embedded skills and API reference.

### Changed

- go-scrapfly 1.10.0: a scrape with a JS scenario and without `render_js` is
  refused rather than sent without its scenario, a `Content-Type` header is read
  in any case of its name, `country` takes lists, exclusions and weights, and an
  extraction waits at least 165 s.
- The vendored browser protocol (`browser_protocol.json`) is the current
  Cloud Browser's.

### Fixed

- Per-request key HTTP mode (`-http` with no key of its own) checks each
  caller's key on the API host the server was started with (`-host`,
  `SCRAPFLY_API_HOST`) and its TLS setting, and gives the caller a client on
  that host and on the Cloud Browser host (`-browser-host`). It checked every
  key on `https://api.scrapfly.io` and gave the caller a client there,
  whatever the server was started with.
- A key the API refuses (401, 403) is refused with 401 before the MCP session
  starts. It was accepted, and every tool call then failed. An API that rate
  limits the check answers 429, and one that fails or cannot be reached 500.
- Every client of the per-request key mode on an API host shares one pool of
  connections to it. Each request opened its own.
- `cloud_browser_open` opens a tab when the Cloud Browser session starts with
  none, as a session not opened through `browser_unblock` does. It failed with
  "no page target found".
- `cloud_browser_open` declares the page it opens on as the session's
  `target_url`, which routes the session and picks its fingerprint for that
  site.
- `cloud_browser_close` forgets the session it closes. The session stayed in
  `cloud_browser_sessions` and the session tools kept driving its closed
  connection.
- `cloud_browser_close` leaves the session tools (`click`, `take_snapshot`, ...)
  published. It removed them from `tools/list` until the next open.
- `dropdown_options` answers the value, label and selection of every option of
  the `<select>` a snapshot uid names. It answered a hint.
- `select_option` picks the option of the `<select>` a snapshot uid names, by
  its value or else its visible text, and fires `input` and `change`. It
  failed with "Only css/xpath selector supported".

## 1.6.1

- `npx scrapfly-mcp` runs: the npm package has a `scrapfly-mcp` command that
  serves the remote server (`https://mcp.scrapfly.io/mcp`) over stdio through
  `mcp-remote`, so an MCP client installing the npm package from the MCP
  Registry entry gets a working server. With `SCRAPFLY_API_KEY` set it sends
  the key as a bearer token, otherwise it signs in with OAuth. The package
  ships only that command: it held the Go sources, and no executable, before.

## 1.5.3

- Built on go-scrapfly v1.8.0, up from v1.7.0, which go-scrapfly retracted.
  Every other tool sends the same requests and returns the same results as in
  1.5.2, and the tool names, input and output schemas, annotations and server
  capabilities are unchanged.
- The alert tools' descriptions say which project an API key reaches:
  `alert_list` and `alert_count_active` read the key's own project,
  `alert_preview` previews it and `alert_create` binds the alert to it. A
  `project_uuid` naming another project lists or counts nothing, and
  `alert_create` refuses it with `ERR::ALERT::PROJECT_NOT_FOUND`. Only the
  descriptions changed.
- The embedded Web Scraping API reference says that `url` and the `headers`
  values are URL-encoded once, as part of the query string.
- `check_if_blocked` calls the API host the server was started with (`-host`,
  else `SCRAPFLY_API_HOST`): it called the default host whatever `-host` said.

## Earlier releases

Not tracked in this file: see the repository's tags.
