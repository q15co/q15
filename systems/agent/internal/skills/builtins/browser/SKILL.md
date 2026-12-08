---
name: browser
description: Use Chromium to open pages, inspect rendered content, follow links, fill forms, and take screenshots through q15's egress proxy.
tools:
  - exec
  - load_image
---

# Browser

Run `agent-browser` in `exec` with these `packages` for each call:

```json
["nixpkgs#agent-browser", "nixpkgs#chromium", "nixpkgs#nss.tools"]
```

q15 sets the proxy and its CA for the browser. The browser imports the CA into an isolated trust
store and verifies HTTPS certificates. Use a distinct `--session` name for each task and reuse it
for commands that operate on the same browser.

```sh
agent-browser --session browse-task open https://httpbingo.org/html
agent-browser --session browse-task snapshot -i
```

Use `snapshot` without `-i` for the whole accessibility tree. Inspect the rendered content after
opening a page. An `open` command can finish even when the page contains a proxy error. If the proxy
refuses the request, report the destination and reason shown in the page.

Use the element references from the latest snapshot to interact with the page. Take a new snapshot
after navigation or a change to the page.

```sh
agent-browser --session browse-task click @e1
agent-browser --session browse-task fill @e2 'search text'
agent-browser --session browse-task screenshot /workspace/page.png
```

Call `load_image` on `/workspace/page.png` when you need to inspect the screenshot. Close the
session when done:

```sh
agent-browser --session browse-task close
```
