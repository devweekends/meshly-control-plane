# 0063. API keys for sandboxes: the machine adds them, the sandbox never holds them

Status: Accepted · 2026-12-30 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes), [0049](0049-sandbox-internet.md) (a sandbox's internet) and the apps' secrets (`internal/cp/secrets.go`) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxsecrets.go`, `sandboxes.go`, `labs.go`; `internal/agent/sandboxkeys.go`, `sandboxnet.go`, `sandboxes.go`; `internal/labguest/sandbox_env.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

An agent's code in a sandbox often calls another service: a model (OpenAI, Anthropic), GitHub, a database's HTTP API. Each needs a key. Today the only way is to pass the key in: as a run's variable, or written into a file. Then the key is inside the sandbox, and so is code nobody checked: what the model wrote, a package it installed, a web page it read. Any of them can print the key, write it to a file the agent shares, or send it somewhere. That is how keys leak.

Anthropic's own agent sandboxes and some sellers (E2B's and Vercel's egress proxies) solve this by keeping the key outside: the sandbox holds a stand-in, and the network on the way out swaps it for the key. We have the right place for that already: every sandbox with the internet reaches it only through its machine's filter (0049).

## Options

**Where the key is added:**

1. **On the control plane**, as community apps' keys are (`/egress`, secrets.go): the app calls our address, which calls the API. That changes every program's address (`OPENAI_BASE_URL`), and doesn't work for programs that can't be pointed elsewhere (git, a browser).
2. **In the machine's filter** (chosen). The filter already sees every connection the sandbox makes. For a key's websites, it reads the requests and adds the key; programs call the real address, as they would anyway.

**How the filter reads an HTTPS request:** it can't without being the website to the sandbox. It answers the sandbox's TLS with a certificate for that name, signed by an authority of its machine's own, which the sandbox trusts (its guest agent puts it in its trust store). The filter then calls the real website over TLS checked as usual. This happens only for the websites a key is for; every other website stays end to end, byte for byte (0049).

**What the sandbox sees in place of the key:**

1. **Nothing**: the filter adds a header. But each API wants its key in its own place (`Authorization: Bearer`, `x-api-key`, a query, a Basic login), and SDKs refuse to start without a key.
2. **A placeholder in the key's variable** (chosen). `OPENAI_API_KEY` holds `meshly-secret-` and 32 letters and digits, made for that sandbox and that key alone. SDKs start, put it where their API wants it, and the filter swaps it in headers (a Basic login's password too), paths and queries.

## Decision

**Keeping a key:** `PUT /sandbox/v1/secrets/{name}` with `{"value": "sk-…", "hosts": ["api.openai.com"]}`, or the Secrets card on the dashboard's Sandboxes page.

- The name is the variable sandboxes see it in: letters, digits and `_`, not starting with a digit, at most 64. Names a sandbox sets itself (`PATH`, `HOME`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`...) are refused.
- `hosts` are websites as an internet list has them (`api.openai.com`, `*.example.com`), at most 10; never `*` (any website could read the key), an address, or the platform's own.
- The value is one line, up to 8 KB, sealed with AES-256-GCM under `SECRETS_KEY` with the key's id bound in (as the apps' secrets are), and never shown again: `GET /sandbox/v1/secrets` lists names and hosts.
- The same name again changes its value, its hosts, or both. At most 50 keys a person. A platform without `SECRETS_KEY` answers 409 `not_supported`.
- A changed or deleted key moves on the desired state of the machines whose sandboxes have it, so they hear at once.

**Using one:** `POST /sandbox/v1/sandboxes` with `"secrets": ["OPENAI_API_KEY"]` (at most 20). A name the person doesn't keep answers 400 (field `secrets`). The sandbox's view lists its keys' names.

- It goes only to a machine whose filter can add keys (`machines.sandbox_secrets`): 503 `no_capacity` otherwise, saying so.
- Its machine gets, in its spec, each key's value, placeholder and hosts, and the sandbox's internet list with the keys' hosts added: a sandbox with keys reaches their websites even with no list of its own. Deleted, a key's hosts leave the list again.
- The placeholder is an HMAC of the sandbox's id and the key's name under a key derived from `SECRETS_KEY`: the same every sync, another in every sandbox.

**In the sandbox:** its `init` carries the machine's authority's certificate and each key's placeholder. The guest agent:

- writes the certificate to `/usr/local/share/ca-certificates/meshly-sandbox.crt` and adds it, between marker lines a later `init` replaces, to each of the distribution's bundles that is there (Debian's and Ubuntu's, Fedora's, Alpine's), so curl, git, wget, OpenSSL and Go trust it;
- writes the placeholders down (`/etc/meshly/sandbox.env`) with `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE` pointing at the bundle (Python's requests and httpx, and with them the OpenAI and Anthropic SDKs, bring lists of their own), and `NODE_EXTRA_CA_CERTS` and `DENO_CERT` at the certificate (they add to Node's and Deno's lists). Every run, exec and terminal from then on gets them; a run's own variables win.

**In the filter** (`internal/agent/sandboxkeys.go`): a connection on port 443 whose TLS server name one of the sandbox's keys is for is served by the filter itself:

- a certificate for that name, signed by the machine's authority, made once a week and kept in memory; TLS 1.2 or newer, HTTP/2 or HTTP/1.1;
- each request whose Host isn't that name is refused (421): a CDN shared by many sites can't be made to carry the key to another;
- the key goes in place of each placeholder in the request's header values, a Basic login's password, its path and its query (escaped there), and the request goes to that name over TLS checked against the machine's trusted authorities, HTTP/2 when the website speaks it, WebSockets too;
- answers stream back as they come (a model's tokens arrive one by one), with the key turned back into the placeholder in their headers;
- a new value, new hosts or a deleted key count from the next request; the byte and rate limits count as for any connection (0049).

Port 80 never gets a key: the placeholder goes out as it is. So does a placeholder sent to any website its key isn't for.

**The machine's authority:** an ECDSA P-256 certificate authority, made once per machine in its labs folder (`sandbox-ca.key`, 0600, and `sandbox-ca.crt`), valid 10 years. Only that machine's sandboxes trust it. The agent says `"sandbox_secrets": true` when it gives sandboxes the internet, has its authority, and its guest agent carries the mark `labguest/sandbox-env/v1`.

**In the SDKs and the MCP server:**

- JavaScript: `sandboxes.secrets.set(name, { value, hosts })`, `.list()`, `.delete(name)`; `create({ secrets })`.
- Python: `set_secret(name, value, hosts=...)`, `secrets()`, `delete_secret(name)`, `create(..., secrets=[...])` and the sandbox's `secrets`, sync and async.
- MCP: `sandbox_secrets` lists the person's keys (names and websites), and `sandbox_create` takes `secrets`. There is no tool to add a key: keys stay out of prompts. The instructions tell the agent never to ask for one.

## What it doesn't protect

- **A website that writes the key back** in an answer's body shows it to the sandbox. The filter hides it in answers' headers only.
- **The key's own websites** get it, as they would anyway: code in the sandbox can use the key there for anything the key allows (its quota, its data). A key with narrow rights is still best.
- **The machine** holds the key in memory while a sandbox with it runs. Sandboxes run only on machines the platform's admin trusts (0046), as organizations' apps get their secrets on their own servers.
- **A program that trusts only its own list** and has no way to add one (some pin a certificate) can't use a key this way: its TLS to the key's website fails.

## Measured

Unit tests, run by CI: `internal/agent/sandboxkeys_test.go`, `internal/labguest/sandbox_env_test.go`, `internal/cp/sandboxsecrets_test.go`; the SDKs' fakes and tests. The filter's and the guest agent's tests were also run on Windows, outside the agent package.

- **Filter:** the authority made once and kept, a host's certificate checked against it and reused, a half-missing authority refused; a request through the real filter to a test website with the key added in a Bearer header, `x-api-key`, a query (escaped) and a path, and hidden again in an answer's header; a Basic login; HTTP/2 both ways; a WebSocket's upgrade with the key, then bytes both ways; a new value from the next request; another listed website joined byte for byte with the placeholder untouched; a Host that isn't the TLS's name refused; plain HTTP left alone; a streamed answer's first line arriving on its own; the spec's keys never in a printed spec.
- **Guest agent:** the authority added to a bundle once, replaced by a new one, a linked bundle followed once; no bundle, no `SSL_CERT_FILE`; bad names and values refused; runs get the variables.
- **Control plane:** names, values and hosts refused; the value sealed and never answered; another person's keys unseen; a sandbox with an unknown key, or before any machine adds keys; the machine's spec with value, placeholder (one per sandbox, the same each sync) and hosts on the list; a new value and new hosts reaching the machine with its version moved on; a deleted key gone from the spec and the list; the dashboard's card; no `SECRETS_KEY`.

Not yet tried on a real Firecracker machine.

## Not yet

- **Keys in a request's body** (some APIs take one there).
- **Hiding a key written back in a body**, by rewriting answers as they stream.
- **Per-key limits**: how many calls or how much a sandbox may spend through a key.
- **Keys for an organization**, shared by its members.
