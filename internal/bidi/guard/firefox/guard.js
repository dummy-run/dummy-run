// The guard in Firefox: an extension that refuses what no tab owns and the target doesn't allow. The engine writes
// config.js beside it, with the rules in cfg.
//
// WebDriver BiDi reports only requests that belong to a tab, so a shared or service worker's would go out unseen.
// Firefox shows those to an extension with a tab ID of -1. A tab's own requests are left to BiDi. The rules never
// change while the browser runs. The extension has no page a website can load and takes no messages, so a website can't
// reach it. Anything that goes wrong here refuses the request.
"use strict";

const everything = { urls: ["<all_urls>"] };
const reads = new Set(["GET", "HEAD", "OPTIONS"]);
const named = new Set([...reads, "POST", "PUT", "PATCH", "DELETE", "CONNECT"]);
// nosemgrep: javascript.lang.security.audit.detect-non-literal-regexp.detect-non-literal-regexp -- the engine writes these from escaped paths
const refuse = (cfg.rules.refuse || []).map((p) => ({ ...p, regexp: new RegExp(p.regexp, "i") }));
const ports = { "http:": "80", "ws:": "80", "https:": "443", "wss:": "443" };

function has(scope, u, host) {
  if (scope.any) return true;
  if ((scope.sites || []).some((s) => host === s || host.endsWith("." + s))) return true;
  const origin = `${u.protocol}//${host.includes(":") ? `[${host}]` : host}:${u.port || ports[u.protocol]}`;
  return (scope.origins || []).includes(origin);
}

function allowed(d) {
  const u = new URL(d.url);
  if (!(u.protocol in ports)) return true; // data: and blob: never leave the browser
  const host = u.hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "").toLowerCase();
  const method = d.method.toUpperCase();
  if (d.type === "websocket" && !has(cfg.rules.sockets, u, host)) return false;
  if (!reads.has(method) && !has(cfg.rules.writes, u, host)) return false;
  if (d.type === "main_frame" && !has(cfg.rules.pages, u, host)) return false;
  const kind = named.has(method) ? method : "OTHER";
  return !refuse.some(
    (p) => (!p.methods || p.methods.includes(method) || p.methods.includes(kind)) && (p.hosts || []).includes(host) && p.regexp.test(d.url),
  );
}

// The engine's proxy answers these addresses itself. A website can't know them: each launch has its own.
const [probe, ready, refused] = ["probe", "ready", "refused"].map((name) => cfg.base + name);

browser.webRequest.onBeforeRequest.addListener(
  (d) => {
    try {
      if (d.tabId !== -1 || d.url === ready || d.url === refused || allowed(d)) return {};
      if (d.url !== probe) {
        const body = JSON.stringify({ method: d.method, url: d.url, type: d.type });
        fetch(refused, { method: "POST", body }).catch(() => {});
      }
    } catch (e) {
      // Refused below.
    }
    return { cancel: true };
  },
  everything,
  ["blocking"],
);

browser.webRequest.onAuthRequired.addListener(
  (d) => {
    const ours = d.isProxy && d.challenger.host === "127.0.0.1" && d.challenger.port === cfg.port;
    return ours ? { authCredentials: { username: cfg.username, password: cfg.password } } : {};
  },
  everything,
  ["blocking"],
);

// The engine uses the browser only once the proxy has seen "ready", and not at all if it sees "probe", which is a write
// the listener above should have refused.
(async () => {
  if (!cfg.rules.writes.any) await fetch(probe, { method: "POST" }).catch(() => {});
  await fetch(ready, { cache: "no-store" });
})();
