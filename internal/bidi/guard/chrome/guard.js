// The engine's side of the guard in Chrome. It runs in the extension's own page, which no website can reach.
//
// Chrome enforces the rules itself. This page only loads them, tells the engine what they refused, and gives Chrome
// the password for the engine's proxy.
const guard = {
  async start(json, tell) {
    const cfg = JSON.parse(json);
    chrome.webRequest.onAuthRequired.addListener(
      (d, answer) => {
        const ours = d.isProxy && d.challenger.host === "127.0.0.1" && [cfg.port, +cfg.sockets].includes(d.challenger.port);
        answer(ours ? { authCredentials: { username: cfg.username, password: cfg.password } } : {});
      },
      { urls: ["<all_urls>"] },
      ["asyncBlocking"],
    );
    chrome.webRequest.onErrorOccurred.addListener(
      (d) => {
        if (d.error !== "net::ERR_BLOCKED_BY_CLIENT") return;
        tell(JSON.stringify({ method: d.method, url: d.url, type: d.type }));
      },
      { urls: ["<all_urls>"] },
    );
    const rules = [];
    for (const { fallback, ...rule } of cfg.rules) {
      const c = rule.condition;
      if (c.regexFilter && !(await chrome.declarativeNetRequest.isRegexSupported({ regex: c.regexFilter })).isSupported) {
        delete c.regexFilter;
        c.urlFilter = fallback;
      }
      rules.push(rule);
    }
    await chrome.declarativeNetRequest.updateSessionRules({ addRules: rules });
    const [on, sets] = await Promise.all([
      chrome.declarativeNetRequest.getSessionRules(),
      chrome.declarativeNetRequest.getEnabledRulesets(),
    ]);
    if (on.length !== rules.length || !sets.includes("defaults")) throw new Error("Chrome did not take every rule");
    // A write the rules above should refuse. If it reaches the proxy, the engine won't use this browser.
    if (cfg.probe) await fetch(cfg.base + "probe", { method: "POST" }).catch(() => {});
    // WebSockets have a proxy port of their own. Chrome has to learn its password here, since it can't ask this page for
    // it when a shared worker opens one. The proxy turns this one away.
    await new Promise((done) => {
      const s = new WebSocket(cfg.base.replace("http:", "ws:") + "socket");
      s.onerror = s.onclose = done;
    });
    const res = await fetch(cfg.base + "ready", { cache: "no-store" });
    if (res.status !== 204) throw new Error("the proxy answered " + res.status);
    return true;
  },
  // signin swaps the rule that lets the sign-in request through. Null takes it away.
  async signin(json, id) {
    const rule = JSON.parse(json);
    await chrome.declarativeNetRequest.updateSessionRules({ removeRuleIds: [id], addRules: rule ? [rule] : [] });
    const left = (await chrome.declarativeNetRequest.getSessionRules()).some((r) => r.id === id);
    if (left !== !!rule) throw new Error("Chrome did not change the sign-in rule");
    return true;
  },
};
globalThis.dummyrunGuard = guard;
