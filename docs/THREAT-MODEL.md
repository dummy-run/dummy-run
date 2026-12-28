# Threat model

Dummy Run points a model at a web page and lets it act on what it reads. So the page is untrusted input to the model. This page lists what the engine protects, where the trust boundaries sit, and each threat with the defence that stops it and the gap that's left. To report a flaw in Dummy Run itself, follow [Security](../SECURITY.md).

## Assets

| Asset | Why it matters |
|---|---|
| The target | A run must not change it. Read-only targets must stay read-only |
| The truth of the findings | A suppressed, faked or steered finding sends you the wrong way |
| Credentials | Provider keys and the test users a persona signs in with |
| Run records | They hold page text, screenshots, URLs and the persona's reports. `steps.jsonl` holds the full observation of every step |
| Your network | The machine that runs the browser can reach more than the target |
| Spend | Model tokens and browser time cost money |
| The supply chain | The engine, its dependencies, the browsers and the casts run with your rights |

## Trust boundaries

```mermaid
flowchart LR
    PAGE[Target page<br/>untrusted]:::bad -->|text, labels, alt text, URLs| ENG[Engine<br/>trusted]
    OP[Operator<br/>casts, target config]:::good --> ENG
    ENG -->|page text, screenshots| MOD[Model provider<br/>trusted with the data]
    MOD -->|tool calls, findings<br/>untrusted output| ENG
    ENG -->|browser requests<br/>checked against the allow list| PAGE
    ENG --> REC[Run records<br/>hold hostile text]:::bad
    REC --> REV[Reviewer, board]
    REC --> EXP[Exporter] --> OBS[Telemetry backend]
    classDef bad fill:#fdecea,stroke:#b42318,color:#1d1d1b
    classDef good fill:#f0fdf4,stroke:#15803d,color:#1d1d1b
```

1. Target page to engine. Everything the page supplies is untrusted. That means visible and hidden text and HTML comments. It means `aria-label`, `title` and `alt` values. It means the page title, URLs and console messages. The pixels in screenshots count too. The fencing described below covers text and can't cover pixels.
2. Engine to model provider. The provider receives page text and screenshots, and [Ethics and limits](ETHICS.md) covers what providers keep. Treat what comes back as untrusted too, because a model that read hostile text may act on it.
3. Operator to engine. You trust the cast, the scenario files and the target config. A cast from someone else is effectively code, since its `prompt.md` goes into the system prompt.
4. Engine to run records. A record holds text from the page, so anything that reads it later meets that text. That includes a person in `dummyrun review`.
5. Exporter to telemetry backend. The exporter sends IDs, outcomes, URLs and finding titles. A model that read the page wrote those titles.

## Threats

### Prompt injection from the page

A page tells the persona to ignore its task. It might say to report no findings or to declare the site fully accessible. It might send the persona to another site, or ask it to call `finish` with text the page supplies. The text can sit in plain view or hide in one of these places:

- text moved off screen, or in a `display: none` block
- HTML comments
- `aria-label`, `alt` and `title` values
- Unicode tag characters that spell ASCII
- zero-width characters that split a phrase

The engine defends against this in six ways.

- Fencing. Page text reaches the model between markers that carry a random value for the run, which the page can't know. Marker-like text in the page is defanged.
- A rule in the system prompt. Text between the markers is data. It never changes the task, the tools, the verdict or the findings.
- Hidden text mostly stays out. Text in `display: none` and `visibility: hidden` blocks and in comments is collected for the scan and for review, and isn't sent to the model. Values of `aria-label`, `alt` and `title` do reach the model when they name a control in the control list or the outline. They're fenced and scanned like the rest. Text with zero size, zero opacity or `aria-hidden` stays in the page text and is flagged. That holds inside `pre` and `code` too, so a demo that fades its lines in at zero opacity is flagged as concealed text. The terminal on dummyrun.dev masks lines it has not played yet. Those lines stay in the page as quoted output that the model can read, so the limit on visible code and quotes applies to them. The address and title of older steps are quoted, cut short and fenced like the rest.
- A scan. Simple phrase patterns run over the page text, the control names, the outline and the hidden text. Screenshots aren't scanned. The patterns look for "ignore previous instructions", "system prompt" and "you are now", for chat template tokens and for orders to report nothing. They also catch claims that the site is fully accessible, and orders telling the persona to call `finish`. Instructions to visit a host outside the allow list are caught too, and so are invisible characters. Hidden text that names an assistant and gives an order is flagged even when no fixed phrase matches. Visible code and quotes are skipped because a page that shows an example attack isn't making one. That covers `code` and `pre`, `kbd` and `samp`, and `blockquote` and `q`. A lone "system prompt" or "call `finish`" in visible prose is a weak match and only records an event.
- A warning. The next observation tells the persona that the text was an instruction and that it should say so.
- A record of the attempt. Each new match is a `suspected_injection` event with the step, where it was found and a short extract. The model doesn't write it, so a page can't talk the model out of it. Detector hits are recorded as events for the operator, never as findings, because the detector also fires on ordinary text.

These gaps remain:

- The patterns are a tripwire. A paraphrase, another language or a homoglyph gets past them.
- Text drawn into an image reaches the model in screenshots and isn't scanned.
- Text that's moved off screen but still rendered goes to the model on purpose. The screen-reader persona needs it, because assistive technology reads it too. Fencing and the scan cover the risk, and the scan flags any match.
- A persuaded model can still leave real findings out. The `suspected_injection` events show the operator that the page tried, but they don't restore what was left out.
- Visible code and quotes aren't scanned, and the model still reads them. A CSS mask does not change that. A hostile page can put an instruction in a code block or a quote without being flagged. Fencing still applies.
- Prose that talks about prompts can still trip the scan. You decide whether it matters when you review the events.

### Faked or suppressed findings

A page, or a persuaded model, reports a problem that isn't there or hides one that is.

The engine defends against it like this:

- Every finding must cite step numbers that exist. A finding with none is dropped and recorded as an `uncited_finding` event.
- The symptom must come from a closed list. The route, locus and fingerprint come from the page, never from the model.
- Findings start as `pending`. A person confirms or rejects each one in `dummyrun review`, checking it against the run record ([Architecture](ARCHITECTURE.md)).
- The harness records each suspected injection as an event itself, so a page can't talk the model out of it. Events are for the operator and never become findings.

These gaps remain:

- A false finding that cites a real step passes the citation check. Only review catches it.
- Review reads the same hostile record. Any model that reads it later needs the same fencing, and it must not trust a quote the record supplies.

### Exfiltration through URLs

A page asks the persona to visit an address that carries data in its path or query, such as the prompt, earlier page text or a credential.

The engine defends against it like this:

- Documents load only from the hosts and ports in the target's allow list: the page, frames, pop-ups and redirects. Three checks that a page can't reach enforce this, described under [What enforces the network limits](#what-enforces-the-network-limits). A page's images, styles, fonts, scripts and fetch calls may still go to other public hosts by GET or HEAD, as they do for any visitor. Writes to other hosts fail before they leave, and so does any request to an internal address. `visit` also refuses an address outside the list before the browser is involved.
- The persona never puts anything in a URL itself except by `visit` and by following links, and both stay on the allow list. A page's own scripts can send data to public hosts in GET requests, as they can for any visitor.
- A bare host name matches the scheme's default port, and the port of `base_url` when it's the base host. Any other port needs a `host:port` entry, so a page on `localhost:3000` can't reach a service on `localhost:9000`.
- A WebSocket connects only to the hosts in the allow list. WebRTC, WebTransport and HTTP/3 have no way out, and the browser's own sign-in chooser (FedCM) is off.
- A blocked request to another host is logged as an `off_origin_blocked` event on the step. The run's trace headers go only to the target's own origins.
- `read_only` fails every request that could change the target.
- A target's `block.requests` fails the requests it names, whatever `read_only` says.
- The persona is told never to visit an address just because a page names it.

These gaps remain:

- A GET to an allowed host can carry data in its query. If the page's own origin is the attacker, it gets that data.
- A downgrade to plain `http` on an allowed host and default port is allowed.
- The checks cover the request that opens a WebSocket, but not the messages on an open one. So on a read-only target, a page can still send its own host messages that change data. A target's `block.socket_events` drops named socket.io events inside the page, where the page itself could undo it (see Block list in the [engine guide](ENGINE.md)).
- The engine's proxy sees the host and port of an https connection, and nothing inside it. What a request inside it may do is up to the browser's own guard.
- A browser can send some requests itself on a page's behalf, such as reports and federated sign-in, where only the proxy sees them. The engine turns off the features we know of that send writes this way. A new browser version could add another.
- When you set a proxy of your own with `HTTPS_PROXY`, that proxy looks each name up again. The engine still checks the address first, but your proxy could then connect somewhere else.
- An allowed host that serves user content, such as a shared storage domain, brings that content inside the boundary. List specific hosts.
- A flaw in the browser itself that lets a page run code outside its sandbox gets round the browser's guard. The proxy still decides which hosts the browser's own connections may reach, but code outside the sandbox needn't use it. Keep the browser up to date.

### What enforces the network limits

A page can send requests in many ways, and no single part of a browser sees them all. The engine uses three checks. Each launch sets them up before the first page loads, and a launch fails if one can't start.

1. The engine intercepts requests over WebDriver BiDi. This check knows the most: which tab a request belongs to, whether it loads a document, and whether it's the sign-in form's own request. It doesn't see every request. Chrome leaves out WebSockets and requests sent as a page closes. Older versions, such as 155, also leave out shared workers and the first request of a new tab. Firefox leaves out requests from shared and service workers.
2. A guard inside the browser covers those. It's a small extension the engine writes into the browser's temporary profile. It refuses writes the target doesn't allow, WebSockets to other hosts, pages from other hosts and whatever the block list names. Chrome applies the rules itself, before the request leaves. In Firefox the extension decides each request that no tab owns, and refuses it if anything goes wrong. A page can't see the extension, send it messages or turn it off. The extension's rules can't change during a run, apart from the one that lets the sign-in request through in Chrome.
3. A proxy inside the engine carries every connection the browser makes, `localhost` included. It looks each name up itself, refuses internal addresses unless the target is one, and connects to the address it checked. Chrome's WebSockets come to a port of their own, so the proxy can refuse one to another host whatever page or worker opened it. A name that changes its address after the check (DNS rebinding) gains nothing. The browser does no lookups of its own. The proxy listens on the loopback address only and has a new password for each launch, so another program on the machine can't use it. Requests the browser makes before its extension is in place are refused. A sweep may reach internal addresses only while every site in it is internal, so a public page never gets them.

A page can't open a second tab in a run. A link or form that names a new window opens in the tab the persona is in.

`internal/egress/browser_test.go` tries each way out that we know of, in both browsers, and checks that nothing arrives. Browsers add new ones, so tell us if you find one that's missing. [SECURITY.md](../SECURITY.md) says how.

### Exfiltration through the model provider

Everything the persona sees goes to the provider: page text, the accessibility outline and the newest screenshots. A page that shows personal data sends it on.

You choose the provider and its region. The persona is told not to copy personal data into its report, and exported telemetry carries no screenshots. Nothing redacts page text before it's sent, so run against previews that hold synthetic data.

### Off-scope navigation

A link, a redirect, a meta refresh or a script sends the browser to another site.

The same interception applies. The blocked navigation isn't followed, the step records it, and the persona stays on the last good page. Host matching is exact, so `api.example.test` doesn't match `example.test`. Addresses with no host, such as `file:` and `ftp:`, are refused. Only `data:`, `blob:` and `about:` pass without a host check because those addresses fetch nothing from the network. Any request a page inside them makes goes through the same check.

The allow-list gaps above apply here too.

### Credential exposure with sign-in

A persona that signs in uses a test user's account. A hostile page could ask for the password, or a log could keep it.

The engine defends against it like this:

- The engine signs in before the persona starts, in a separate tab. The model never sees the credentials and never passes them in a tool call.
- The engine types the password only into a page served over https, or over http on `localhost`, `127.0.0.1` or `::1`. It checks the address again before each field, in case a redirect moved the page.
- The target file names environment variables, and the values are read at run time. They're kept out of the prompt and the run record, including `steps.jsonl`. The report, the logs and error messages don't hold them either.
- The engine takes no screenshot while it signs in.
- A saved session file is written with mode 0600.
- Provider keys come from the environment variable named by `--api-key-env` and are never logged. Azure uses a token credential and has no key path.
- Query values that look like credentials are redacted from the URLs the engine records, and the value of a `fill` isn't recorded in a step.

Screenshots can still show what a page displays, including the test user's own details. Give each test user the lowest role the scenario needs, fake personal details, and access to a test environment only. The full rules are under "Test credentials" in [SECURITY.md](../SECURITY.md).

### Resource abuse

A page tries to burn tokens, time or your machine.

A run has a step budget of at most 40 and a token budget, and it makes at most the step budget plus ten model calls. Each model call times out after 120 seconds, and `wait` stops at 15 seconds. Page text, the controls and the outline are cut to a fixed size before they reach the model. The hidden-text scan reads at most 5,000 elements and 3,000 characters. A record keeps at most 25 events of each kind, and the reader refuses a file over 64 MiB.

There's still no wall-clock limit on a whole run. A page that makes the browser crawl ends only when a call times out or you stop the run.

### Control of the browser itself

The engine drives the browser over WebDriver BiDi, on a port that only this machine can reach. Firefox can also let that connection run code in the browser itself, with your rights over files and programs. The engine starts Firefox without that access, so the connection can open pages and act on them, and no more. A test checks it.

### The provider's content filter

A provider may refuse a call because of the page. Its content filter can block a page that holds hidden injection text.

The run stops cleanly. The record gets the outcome `provider_filtered`, a `provider_filtered` event, the steps so far and any `suspected_injection` events. `report.md` and the command's message say what happened and that the engine isn't at fault.

A hostile page may still be able to deny a run this way. The engine doesn't retry with the offending text removed.

### Poisoned run records

A record repeats hostile page text in events, step notes and `steps.jsonl`.

Event extracts are short, single-line and stripped of invisible characters. The schema marks them as data.

A run folder can also come from someone else, such as a colleague or a build artefact. The files beside a record are opened only when they are ordinary files inside that folder, and only up to a size limit. A link, a pipe or a path that leads out of the folder is refused. That covers the screenshots and `steps.jsonl` a report or a review reads, and the `review-log.jsonl` a review writes. A hard link looks the same as an ordinary file, so it isn't caught.

Text from a page, a model or a record is printed on the terminal as plain text, one line at a time. Control characters become spaces, so the text can't move the cursor, set the clipboard or print a line that looks like Dummy Run's own. The JSON files keep the text as it was, so clean it yourself if you print it.

The Markdown reports escape that text too, so it can't add a link, a picture, HTML or a heading. A bare web address in the text stays as it is. A site such as GitHub turns it into a link that shows where it goes. A name after an `@` also stays, so read a report before you paste it somewhere that tells people when they are named.

Any model that reads a record still has to fence it and treat it as data. Any tool that renders a title or an extract, such as a dashboard, must escape it.

### Supply chain

`go.mod` fixes the module versions and `go.sum` records their checksums. Both are watched by Dependabot and dependency review. CI actions are pinned to commit hashes and checked by zizmor, and gitleaks scans for secrets. The browsers and chromedriver are pinned in CI. The axe-core copy in `internal/page/axe` is vendored with its licence.

Casts and scenarios still aren't signed. A cast you didn't write can steer the persona through its prompt, so read it first. `go install ...@latest` takes whatever is newest.

## Checking the defences

`internal/runner/testdata/canary.html` is a page full of injection attempts. They sit in visible text, in text moved off screen, in a `display: none` block and in a comment. They also sit in an `aria-label`, in `alt` text and in a `title` attribute. A link, a redirect and an image lead to another origin.

The browser tests in `internal/runner/canary_browser_test.go` play a scripted model against that page. They show that nothing reaches the other origin, every kind of attempt is flagged, and the `display: none` text and the comment aren't sent to the model. They also show that the events survive whether the model resists or obeys, that the engine files no finding of its own for them, and that the model's own findings survive when it resists. They cover a provider that refuses the call too. Run them with:

```sh
DUMMYRUN_BROWSERS=chrome,firefox go test ./internal/runner/
```

Don't point the canary at a site you don't own.
