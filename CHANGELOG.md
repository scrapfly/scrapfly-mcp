# Changelog

## Unreleased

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
