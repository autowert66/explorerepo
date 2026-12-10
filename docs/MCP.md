# The MCP server

`explorerepo mcp` serves the same read-only shell as one
[Model Context Protocol](https://modelcontextprotocol.io) tool, from the same binary. It never runs
`ssh` or `git`. The tool is called `explore` and takes `repo`, `script` and an optional `rev`.

This page covers the flags and the rules an operator needs. `explorerepo help mcp` prints the same
material on the command line, and `explorerepo mcp --help` prints a short version.

## Transport

**stdio**: the client starts the server.

```json
{
  "mcpServers": {
    "explorerepo": { "command": "explorerepo", "args": ["mcp"] }
  }
}
```

**Streamable HTTP**: the server listens on a port.

```sh
explorerepo mcp --http                          # 127.0.0.1:8080, POST /mcp, GET /healthz
explorerepo mcp --http 0.0.0.0:8080 --allow-host github.com
```

`--http` takes an optional address (or `$EXPLOREREPO_MCP_HTTP`). A missing host means 127.0.0.1, a
missing port means 8080, and the URL is printed on start. The endpoint answers `GET /healthz` with
`ok`, so it works behind a health check.

Each request is self-contained. `initialize` is answered with a session id for clients that require
one, but the id is never checked again and no state is kept, so instances can sit behind a load
balancer with no affinity. `--no-session-id` stops the server from sending it.

SIGINT and SIGTERM stop accepting requests and let running calls finish, for up to 30 seconds.

## Policy

The operator sets the policy with flags, or with the `EXPLOREREPO_MCP_*` variables listed in
`explorerepo help mcp`. A caller cannot change it, and the CLI's `--transport`, `EXPLOREREPO_AUTH`
and config file are not used.

- Transport is always HTTPS. Local paths, `file://` and ssh specs are refused; an `http://` URL is
  read over HTTPS.
- Hosts that resolve to loopback, private, link-local, carrier-grade NAT or other non-public
  addresses are refused when the connection is made, so a DNS name cannot reach them either.
  `--allow-private-network` lifts this, for a server inside a network you trust. Proxy environment
  variables are ignored, and redirects must stay on the same host, at the same repository path, over
  https, so a renamed or transferred repository cannot step outside an allowlist.
- An explicit port is refused unless it is 443 or the operator named that exact `host:port` in
  `--allow-host` or `--allow-repo`.
- `--allow-host HOST` and `--allow-repo PATTERN` (repeatable, or comma-separated) are the git hosts
  and repositories the `explore` tool may read. They are unrelated to the `Host` header of incoming
  requests (`--trusted-host`). Patterns match the host and path without `.git`:
  `github.com/owner/repo`, `github.com/owner/*` or `gitlab.com/group/sub/*` (a trailing `/*` matches
  everything below). Hosts compare case-insensitively; paths compare exactly, except on GitHub;
  folding is ASCII-only. With neither flag, any public host is allowed. If both are set, a repository
  must pass both.
- `--auth none` (default) is anonymous: public repositories only. `--auth auto` sends the server's own
  token (`EXPLOREREPO_TOKEN`, `GH_TOKEN`/`GITHUB_TOKEN`, `GITLAB_TOKEN`, or `~/.netrc`) to the host a
  call names, so it requires `--allow-host` or `--allow-repo`. The git credential helper is never
  used. `EXPLOREREPO_TOKEN` and a netrc `default` entry apply to every host, so they are sent to
  every allowed host: prefer per-host variables (`GITHUB_TOKEN`, `GITLAB_TOKEN`, a netrc `machine`
  entry) and allow one host. A full 40-hex `rev` is always checked against the remote in this mode,
  so cached objects from another repository are never served for it. Credentialed and anonymous
  caches are kept apart, under `mcp-none` and `mcp-auto` in the cache directory.

```sh
# public repositories on any public host
explorerepo mcp --http :8080
# GitHub and GitLab only
explorerepo mcp --http :8080 --allow-host github.com,gitlab.com
# one repository, or one organization
explorerepo mcp --allow-repo github.com/octocat/Hello-World
explorerepo mcp --allow-repo 'github.com/acme/*' --auth auto     # private repositories via GITHUB_TOKEN
```

## Browser clients

There is no authentication or OAuth on the endpoint. Run it behind a gateway that provides one.

A page on another origin can only read the answers if the operator names that origin:

```sh
explorerepo mcp --http --allow-origin https://app.example.com
```

`--allow-origin` takes an origin or `*` (repeatable, comma-separated, or in
`$EXPLOREREPO_MCP_ALLOW_ORIGIN`). The endpoint answers the preflight, sends
`Access-Control-Allow-Origin`, and refuses a request that carries any other origin, naming it in the
server log. It is off by default, so only a browser client needs it.

`*` is refused together with `--auth auto`: it would let any page on the web spend the server's
credential on the repositories the allowlist names.

The `Host` check is a separate matter. With `--auth none` the endpoint serves public repositories
only, so a DNS-rebinding page has nothing to steal. With `--auth auto` a loopback listener accepts
only loopback `Host` headers; name the others with `--trusted-host HOST`, or accept any with
`--trust-any-host` (the old name `--disable-localhost-protection` still works). A refused request
gets a 403 that names the flag to pass.

## Tunnel or reverse proxy

```sh
cloudflared tunnel --url http://127.0.0.1:8080     # prints https://NAME.trycloudflare.com
explorerepo mcp --http                             # the endpoint is https://NAME.trycloudflare.com/mcp
# with --auth auto, also: --trusted-host NAME.trycloudflare.com
```

## Hosting

The endpoint needs nothing but a port, so it runs on any container host or VPS. The `Dockerfile`
builds an image, and a tag publishes it to `ghcr.io/autowert66/explorerepo` for linux/amd64 and
linux/arm64:

```sh
docker run --rm -p 8080:8080 ghcr.io/autowert66/explorerepo
docker run --rm -p 8080:8080 ghcr.io/autowert66/explorerepo mcp --http 0.0.0.0:8080 --allow-host github.com
```

`explorerepo` is the image's entrypoint, so arguments replace the default command. With none it
listens on `$PORT`, the variable Render, Railway, Koyeb and Cloud Run set, and on 8080 when that is
unset.

Render also builds the repository without Docker: **New → Web Service → Public Git Repository**,
language Go, build command
`CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o explorerepo ./cmd/explorerepo`, start command
`./explorerepo mcp --http 0.0.0.0:$PORT --cache-dir /tmp/cache --max-memory 350M --max-concurrent 4`,
health check `/healthz`.

## Resources and limits

All calls share one HTTP client with keep-alive connections and one object store.

- `--cache-dir DIR` puts the cache under `DIR/mcp-AUTH`, so public and credentialed servers never
  share one. `DIR` defaults to the cache directory and is bounded by `EXPLOREREPO_CACHE_MAX`.
  `--no-cache` keeps everything in memory.
- The memory-only store is 64 MiB and shared by concurrent calls, so large repositories or objects
  may fail. Use a disk cache for hosted use.
- Resolved refs are reused for `--refs-ttl` (30s).
- At most `--max-concurrent` (8) calls run at once; the rest wait.
- Each call has `--timeout` (60s, queue time included), `--max-output` (200K), `--max-fetch` (256M)
  and `--max-files` (20000) limits, as on the command line. `--max-request` (1M) bounds a request
  body.
- `--max-memory` (2G) bounds the whole server's heap. Above it the newest running call is cancelled
  with a "memory limit exceeded" tool error. The check runs every 50 ms, so the bound is
  approximate: it cancels the newest call, not necessarily the one using the most.
- A panic in one call becomes a tool error and does not stop the server.
- Inside a call, `help` describes only what the server offers.

## Exit codes

`explorerepo mcp` exits 0 after a clean shutdown or `--help`, 2 for a usage error (bad flag or
unexpected argument), and 128 for a setup error such as `--auth auto` without `--allow-host` or
`--allow-repo`.
