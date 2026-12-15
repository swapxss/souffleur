# WebSearch's search model

The built-in WebSearch tool does not search in the main thread. Claude Code sends a separate request to a model that has the server-side `web_search` tool, and passes the main model the summary that model writes. This is that request, from Claude Code 2.1.345 under `claude -p`, captured against a stand-in API (see [README](README.md)). The query was `SEARCHQUERY weather in Lisbon`.

The system prompt is three blocks:

```text
x-anthropic-billing-header: cc_version=2.1.345.0a5; cc_entrypoint=sdk-cli;
```

```text
You are a Claude agent, built on Anthropic's Claude Agent SDK.
```

```text
You run a web search for another Claude model, which is waiting on the result and can search again. Search once, then reply with a brief summary of the results.
```

The user message is the query behind a fixed prefix:

```text
Perform a web search for the query: SEARCHQUERY weather in Lisbon
```

Tools: `[{"type": "web_search_20250305", "name": "web_search", "max_uses": 8}]`. Model: `claude-opus-5-5` (the main model's id in this run). No thinking.

The query is the only part of this request that the main model writes, and the only part a mod can reach. souffleur's `websearch.md` goes there: the mod puts its text and a blank line in front of the query, and Claude Code then builds the user message as `Perform a web search for the query: ` followed by that. The three system blocks stay as they are.
