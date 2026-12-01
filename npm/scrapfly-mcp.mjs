#!/usr/bin/env node
// Serves the hosted Scrapfly MCP server over stdio through mcp-remote.
// SCRAPFLY_API_KEY, when set, is sent as a bearer token; without it, mcp-remote signs in with OAuth.
// SCRAPFLY_MCP_URL replaces the server URL.
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import { pathToFileURL } from 'node:url';

const require = createRequire(import.meta.url);
const manifest = require.resolve('mcp-remote/package.json');
const proxy = join(dirname(manifest), require(manifest).bin['mcp-remote']);

const url = process.env.SCRAPFLY_MCP_URL || 'https://mcp.scrapfly.io/mcp';
const key = process.env.SCRAPFLY_API_KEY?.trim();
const auth = key ? ['--header', `Authorization: Bearer ${key}`] : [];

// Runs mcp-remote in this process with the server URL and the auth header as its arguments.
process.argv = [process.argv[0], proxy, url, ...auth, ...process.argv.slice(2)];
await import(pathToFileURL(proxy).href);
