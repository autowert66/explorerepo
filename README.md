# explorerepo

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/demo-dark.svg">
    <img src="docs/demo-light.svg" width="960" alt="explorerepo greps and reads kernel/sched/core.c in torvalds/linux in 2.0 s and 653 KB, against 33.7 s and 291 MB for git clone --depth 1">
  </picture>
</p>

explorerepo lets an AI agent read or search a remote git repository without cloning it and without
the GitHub API. It speaks **Git protocol v2** over HTTPS or SSH and uses **filtered fetch**
(`tree:0`, `blob:none`), the same server-side filtering as `git clone --filter`, so the server sends
only the commit, trees and blobs a command touches. Requests go to the repository's own
`git-upload-pack`, which GitHub and gists, GitLab, Bitbucket, Codeberg and googlesource.com serve.

Install one Go binary and add a line to your global `AGENTS.md` or `CLAUDE.md`, and an agent that
needs a single file stops cloning the whole repo. It runs `ls`, `cat`, `head`, `tail`, `sed`,
`grep`, `rg`, `find` and more against the remote tree, over HTTPS or SSH.

```sh
go install github.com/autowert66/explorerepo/cmd/explorerepo@latest
```

Add this line to `AGENTS.md` or `CLAUDE.md`:

```markdown
To read or search the source of any remote git repo (a library, a dependency, a tool you are asked about), run `explorerepo --repo ORG/REPO -c '<script>'` in your shell (it is a CLI, not an MCP tool) instead of cloning, fetching raw GitHub URLs, `gh api`, or answering from memory; it is a read-only shell over the default branch (ls, tree, cat, head, sed -n, grep -A/-B/-C, rg, find, wc, sort, pipes, loops; no awk). Each call costs a network round trip, so aim for 2-3 calls: (1) orient and locate in one script, e.g. `-c 'tree -L 2 -d; echo "## hits"; grep -rn -m 30 "KEYWORD" src --include="*.rs"'`; (2) read every relevant range at once, e.g. `-c 'sed -n "40,120p" src/a.rs; echo "## b.rs"; grep -n -A 25 "fn name" src/b.rs'`; then answer. Prefer `grep -n -A N` and `sed -n` ranges over `cat` of whole files. `--repo` also takes gitlab.com/GROUP/REPO, gist:ID, any git URL, and `--rev TAG`; `explorerepo help` lists everything.
```

`explorerepo help agents` prints the same line, so `explorerepo help agents >> ~/.claude/CLAUDE.md` works too.

That is the route for agents that have a shell. Chat apps and agents without one can use the same
shell as an [MCP server](#mcp-server): `explorerepo mcp`.

A benchmark with opencode and DeepSeek V4.1 Flash covers 15 questions about real repositories, from
ripgrep to the Linux kernel, Android, Chromium and Kubernetes, three runs each in a fresh container.
With explorerepo installed, agents made **52–57% fewer tool calls**, used **53–63% fewer uncached
input tokens** and answered **45–66% faster**, and every answer was correct either way: Kubernetes's
default eviction thresholds took 3.3 tool calls instead of 13.7. One model and one agent harness;
[`docs/BENCHMARK.md`](docs/BENCHMARK.md) has the tables and limits, and `bench/` reruns it.

Then agents work in place:

```sh
explorerepo --repo octocat/Hello-World -c 'ls -la; head -20 README'
explorerepo --repo github.com/torvalds/linux --rev v6.11 -c 'grep -rn "sched_tick" kernel/sched | head'
explorerepo --repo torvalds/linux ls kernel
explorerepo --repo torvalds/linux pull drivers/gpu/drm/i915 ./i915
```

## Comparison with other approaches

`git clone --depth 1` downloads every file at the tip: 291 MB and 33.7 s for torvalds/linux (see the demo
above), for an agent that wanted one file.

`git clone --filter=blob:none --no-checkout --depth 1` is the closest alternative, and it works: `git grep`
fetches the missing blobs on demand. On torvalds/linux with git 2.56.0, one run each, the clone plus one
`git grep sched_tick` took 23 s and left a 4 MB `.git` directory; explorerepo took 1.7 s for the same 24
matches. The blobless clone fetches the tree of every directory up front, leaves a repository to delete
afterwards, and requires the agent to know the flags. explorerepo fetches only the trees and blobs a command
reads and caches them between calls.

`raw.githubusercontent.com` and the GitHub REST API return one file or one directory listing per request, and
neither can grep. GitHub limits unauthenticated REST requests to 60 per hour per IP address
([GitHub docs](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api)). Both are
GitHub-only. In the small-repository set of the [benchmark](docs/BENCHMARK.md), 89 of the 196 tool calls in the runs
without explorerepo were raw file downloads. `git archive --remote` is rejected by GitHub over both HTTPS and ssh.

Hosted MCP servers expose a fixed set of tools. GitMCP's README lists four: fetch documentation, search
documentation, search code (through GitHub's code search), and fetch a URL. DeepWiki's MCP server returns
pages of a generated wiki and answers questions about them (`read_wiki_structure`, `read_wiki_contents`,
`ask_question`). Neither lists a tool for reading a line range of a file or listing a directory, and both
need an MCP entry in the agent's configuration. explorerepo is a command the agent runs in its shell.

gitingest turns a repository into one text digest (summary, tree, contents) to paste into a prompt.
Sourcegraph's `src` is a client for a Sourcegraph instance and searches what that instance has indexed.
explorerepo returns only what the script asks for, from any repository you can reach, at any `--rev`.

## Requirements

- To install: Go 1.26 (the `go` line in `go.mod`). An older Go with toolchain downloads enabled
  (the default since 1.21) fetches it automatically.
- To reach a remote host: nothing at all for a public repository (HTTPS), a token or netrc entry for
  a private one over HTTPS, or the system `ssh` with a key that can reach the host.
- For local repositories and the test suite: `git`.

The protocol probes recorded in `docs/PROBES.md` were run against GitHub and local git 2.56.0.

## Install

`go install` writes the binary to `$GOBIN` (default `$(go env GOPATH)/bin`). If `explorerepo` is not
found afterwards, add that directory to your `PATH`. To uninstall, delete the file. From a checkout,
`make build` writes it to `bin/explorerepo` instead.

## First run

```sh
explorerepo --repo octocat/Hello-World -c 'ls -la; head -5 README'
```

On success you get the repository listing and the file contents:

```
drwxr-xr-x - .
drwxr-xr-x - ..
-rw-r--r-- ? README
Hello World!
```

`ls -l` prints `?` for the size of a blob that has not been fetched yet; the size appears after the
file has been read once.

## Usage

```
explorerepo --repo SPEC [--rev REV] [options] -c 'SCRIPT'
explorerepo --repo SPEC [--rev REV] [options] CMD [ARGS...]     # single builtin, no shell parsing
explorerepo --repo SPEC [--rev REV] [options] < script.sh
explorerepo mcp [--http ADDR] [options]                         # MCP server, see below
explorerepo help [CMD | flags | repos | agents | about | mcp]
explorerepo --help [TOPIC]                                     # same as `help`, brief without a topic
explorerepo --version

options: --rev (alias --hash)  --refresh  --no-cache  --no-mux  --check
         --transport auto|https|ssh (auto)  --auth auto|none|git (auto)  (--https, --no-https: aliases)
         --max-output BYTES (200K)  --max-fetch BYTES (256M)  --max-files N (20000)  --timeout DUR (60s)
         --color auto|always|never (auto)
env:     EXPLOREREPO_REPO (default --repo)  EXPLOREREPO_TRANSPORT  EXPLOREREPO_AUTH  EXPLOREREPO_CONFIG
         EXPLOREREPO_TOKEN  GH_TOKEN  GITHUB_TOKEN  GITLAB_TOKEN  NETRC
         EXPLOREREPO_CACHE  EXPLOREREPO_CACHE_MAX (1G)  EXPLOREREPO_DEBUG=1  NO_COLOR
```

At a terminal, output is colored; pipes, redirects and known agent harnesses get plain text.
`--color`, `NO_COLOR`, `FORCE_COLOR` and `CLICOLOR_FORCE` override that (`explorerepo help flags`
has the details).

`SPEC` accepts `owner/repo` (GitHub), `github.com/owner/repo`, `gitlab.com/group/sub/repo`,
a gist (`gist:<id>`, `gist.github.com/<id>`, or a pasted `https://gist.github.com/<user>/<id>`
URL), `https://host/owner/repo`, `git@host:path.git`, `ssh://user@host[:port]/path`,
`file:///abs/path`, or a local path.
Tested hosts: GitHub and gists, GitLab, Bitbucket, Codeberg/Forgejo/Gitea, and googlesource.com; any
server speaking Git protocol v2 with filtered fetch works. Servers without filter support (git.sr.ht,
git.kernel.org, savannah) are refused with an error. `explorerepo help repos` prints all of this.
To test another host, run `explorerepo --repo SPEC --check`: it tries each transport separately,
in the order a run would, without the object cache or the fallback, and reports each step (connect with protocol v2 and filter
support, refs, commit, one tree, a subtree in one request, a blob) and a verdict.

It exits 0 when at least one transport works and 128 otherwise. `--transport` and `--auth` limit it
the same way they limit a run.
`--rev` accepts a branch, tag (annotated tags are peeled), a `refs/...` name, or a full 40-hex
OID; a tag wins over a branch with the same name, as in git. Abbreviated OIDs are rejected. The
byte flags accept `K`, `M`, and `G` suffixes.

Gists are ordinary git repositories, so everything below works on them unchanged. They live on the
separate host `gist.github.com`, so a `Host github.com` block in `~/.ssh/config` (keys, identity
files) does not apply. Add a matching `Host gist.github.com` stanza if you rely on one. A public gist
is readable anonymously over HTTPS; a secret gist needs a token or an SSH key that has access.

`--repo` (or `EXPLOREREPO_REPO`) is the only required setting; everything else has a default.

### Transports and authentication

`--transport auto|https|ssh` (env `EXPLOREREPO_TRANSPORT`, config key `transport`) picks how to reach
the host. `auto`, the default, tries HTTPS (Git smart HTTP v2, no host API) first and falls back to
ssh if HTTPS fails; a spec written as `git@host:path` or `ssh://...` tries ssh first and falls back to
HTTPS. `https` and `ssh` use only that transport. The object cache is shared between them.
`--https` and `--no-https` are aliases for `--transport https` and `--transport ssh`.

`--auth auto|none|git` (env `EXPLOREREPO_AUTH`, config key `auth`) controls credentials over HTTPS; ssh
always uses your own ssh setup.

- `auto` (default) sends a credential when one is found, without prompting or starting a process:
  `EXPLOREREPO_TOKEN` (any host); `GH_TOKEN`, then `GITHUB_TOKEN` (github.com and gist.github.com);
  `GITLAB_TOKEN` (gitlab.com); otherwise the host's entry (or the default entry) in `~/.netrc`
  (`$NETRC` overrides the path; `_netrc` on Windows). Tokens are sent as HTTP Basic auth (user
  `x-access-token` for GitHub, `oauth2` for GitLab, the `login` for netrc), only over https and only to
  the repository's host: a redirect to another host does not carry them. With no credential the
  request is anonymous.
- `none` never sends a credential and never uses ssh, so only public repositories are readable. Use
  it to hand explorerepo to an agent that must not act with your credentials.
  `--transport ssh --auth none` is a setup error. Refs cached by a credentialed run are never served
  to an `--auth none` run.
- `git` is `auto`, and when no credential is found and the anonymous request is refused, asks
  `git credential fill` once (terminal prompts disabled, 15 s limit) and uses its answer. It is opt-in
  because a credential helper may show a keychain or GUI prompt.

Tokens are never printed; an error for a private or missing repository says where the credential
came from (for example `GITHUB_TOKEN`) or that none was found.

Settings resolve as flag, then environment, then config file, then default. The config file is
`explorerepo/config` under `os.UserConfigDir()` (`~/Library/Application Support` on macOS,
`~/.config` on Linux), or the path in `EXPLOREREPO_CONFIG`; a missing file is fine:

```
# ~/.config/explorerepo/config
transport = auto
auth = none
```

An unknown key or value is a setup error naming the file and line.

The exit status is the script's. Setup errors (auth, repository not found, bad revision) print
`explorerepo: ...` and exit 128. A missing `--repo` exits 2 (usage error). An unknown command exits
127, a timeout exits 124, and an internal error exits 70. Output beyond `--max-output` is cut off
with a notice on stderr; truncation is not an error.

### pull

`pull [-f] PATH [DEST]` is the only command that writes to the real disk. It copies a file or
directory to `DEST` (default `./<basename of PATH>`), refusing to overwrite without `-f` and refusing
`.git` entries and symlink escapes. Use it when you want real tools (`rg`, `cargo`, ...) on a
subtree.

## MCP server

The command line suits coding agents, which have a shell and can run `explorerepo` directly. MCP
suits chat apps and agents without one: `explorerepo mcp` serves the same read-only shell as a
single [Model Context Protocol](https://modelcontextprotocol.io) tool, in the same binary, with no
other dependency (it never runs `ssh` or `git`).

The tool is called `explore` and takes `repo` (the same `SPEC` forms as `--repo`, for HTTPS hosts),
`script` (a shell script, like `-c`) and optionally `rev`. Its description lists the commands and how
to batch them, so a model needs no other instructions. The result is the script's stdout, then its
stderr under a `--- stderr ---` line, then `[exit N]` when the status is not 0; a repository that
cannot be opened (bad spec, refused by policy, not found) is reported as a tool error. `pull` is
disabled, so a call never writes to the server's disk.

**stdio**, for Claude Desktop, Claude Code and other clients that start the server themselves:

```json
{
  "mcpServers": {
    "explorerepo": { "command": "explorerepo", "args": ["mcp"] }
  }
}
```

`claude mcp add explorerepo -- explorerepo mcp` registers it with Claude Code.

**Streamable HTTP**, for hosted use:

```sh
explorerepo mcp --http                          # 127.0.0.1:8080: POST /mcp, GET /healthz
explorerepo mcp --http 9000                     # 127.0.0.1:9000
explorerepo mcp --http 0.0.0.0:8080             # also PORT, :PORT, HOST, [::1]:PORT
explorerepo mcp --http --allow-origin http://localhost:5173   # a web app on another origin
```

`--http` takes an optional address (or `$EXPLOREREPO_MCP_HTTP`): a missing host means 127.0.0.1 and a
missing port means 8080. The URL is printed on start.

The endpoint (`--path`, default `/mcp`) is stateless: it sets no `Mcp-Session-Id`, and each POST is
self-contained, so any number of instances can sit behind a load balancer. There is no
authentication or OAuth; run it behind a gateway that provides it. A reverse proxy on the same host
that forwards its public `Host` header to a loopback listener works as is with `--auth none`, which
never checks the `Host` header: it serves public repositories only, so a DNS-rebinding page has nothing
to steal. With `--auth auto` a loopback listener only accepts loopback `Host` headers; name the others
with `--trusted-host HOST` (repeatable or comma-separated, `$EXPLOREREPO_MCP_TRUSTED_HOST`), or accept
any with `--trust-any-host` (the old name `--disable-localhost-protection` still works). A rejected
request gets a 403 that names the flag to pass. SIGINT and SIGTERM stop accepting requests and let running calls
finish (up to 30 s).

`--allow-origin ORIGIN` (repeatable or comma-separated, `$EXPLOREREPO_MCP_ALLOW_ORIGIN`, `*` for any)
opens the endpoint to a page on another origin, for a web client that calls it from the browser. It
answers the preflight for POST, the only method the endpoint serves, sends
`Access-Control-Allow-Origin`, and refuses a request that carries any other `Origin`, naming it in
the server log. Nothing is allowed by default, so only a browser needs it. With `--auth auto` an
allowed page can spend the server's credential on the repositories the allowlist names, so list only
origins you control; `*` is refused there, because it would hand the credential to any page on the
web.

### Policy

The operator sets the policy with flags (or the `EXPLOREREPO_MCP_*` variables in `explorerepo help mcp`);
a caller cannot change it. The CLI's `--transport`, `EXPLOREREPO_AUTH` and config file are not used.

- Transport is always HTTPS. Local paths, `file://` and ssh specs are refused; an `http://` URL is read over HTTPS.
- Hosts that resolve to loopback, private, link-local, carrier-grade NAT or other non-public
  addresses are refused when the connection is made, so a DNS name cannot reach them either.
  `--allow-private-network` lifts this, for a server inside a network you trust. Proxy environment
  variables are ignored, and redirects must stay on the same host, at the same repository path, over
  https, so a renamed or transferred repository cannot step outside an allowlist.
- An explicit port is refused unless it is 443 or the operator named that exact `host:port` in
  `--allow-host` or `--allow-repo`.
- `--allow-host HOST` and `--allow-repo PATTERN` (repeatable, or comma-separated) are the git
  hosts and repositories the `explore` tool may read; they are unrelated to the `Host` header
  of incoming requests (`--trusted-host`). Patterns match the host and path without `.git`: `github.com/owner/repo`,
  `github.com/owner/*` or `gitlab.com/group/sub/*` (a trailing `/*` matches everything below).
  Hosts compare case-insensitively; paths compare exactly, except on GitHub; folding is ASCII-only. With neither flag, any
  public host is allowed. If both are set, a repository must pass both.
- `--auth none` (default) is anonymous: public repositories only. `--auth auto` sends the server's own
  token (`EXPLOREREPO_TOKEN`, `GH_TOKEN`/`GITHUB_TOKEN`, `GITLAB_TOKEN`, or `~/.netrc`; see above) to
  the host a call names, so it requires `--allow-host` or `--allow-repo`. The git credential helper
  is never used. `EXPLOREREPO_TOKEN` and a netrc `default` entry apply to every host, so they are
  sent to every allowed host: prefer per-host variables (`GITHUB_TOKEN`, `GITLAB_TOKEN`, a netrc
  `machine` entry) and allow one host. A full 40-hex `rev` is always checked against the remote in
  this mode, so cached objects from another repository are never served for it. Credentialed
  and anonymous caches are kept apart, under `mcp-none` and `mcp-auto` in the cache directory.

```sh
# public repositories on any public host
explorerepo mcp --http :8080
# GitHub and GitLab only
explorerepo mcp --http :8080 --allow-host github.com,gitlab.com
# one repository, or one organization
explorerepo mcp --allow-repo github.com/octocat/Hello-World
explorerepo mcp --allow-repo 'github.com/acme/*' --auth auto     # private repositories via GITHUB_TOKEN
```

### Behind a tunnel or reverse proxy

```sh
cloudflared tunnel --url http://127.0.0.1:8080     # prints https://NAME.trycloudflare.com
explorerepo mcp --http                             # the MCP endpoint is https://NAME.trycloudflare.com/mcp
# with --auth auto, also: --trusted-host NAME.trycloudflare.com
```

### Hosting

The endpoint keeps no state between calls and needs nothing but a port, so it runs on any container
host or VPS. The `Dockerfile` builds that image, and a tag also publishes it to
`ghcr.io/autowert66/explorerepo` for linux/amd64 and linux/arm64:

```sh
docker run --rm -p 8080:8080 ghcr.io/autowert66/explorerepo   # mcp on 0.0.0.0:$PORT, cache in /tmp/cache
docker run --rm -p 8080:8080 ghcr.io/autowert66/explorerepo mcp --http 0.0.0.0:8080 --allow-host github.com
```

`explorerepo` is the image's entrypoint, so arguments replace the default command and flags pass
through unchanged; with none, it listens on `$PORT`, the variable Render, Railway, Koyeb and Cloud Run
set, and on 8080 when that is unset. As above, the endpoint has no authentication: host it where that
is acceptable, or put a gateway in front. A web client on another origin also needs
`--allow-origin`; without it the browser cannot read the answers.

Render also builds the repository itself, without Docker: **New → Web Service → Public Git
Repository**, language Go, build command
`CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o explorerepo ./cmd/explorerepo`, start command
`./explorerepo mcp --http 0.0.0.0:$PORT --cache-dir /tmp/cache --max-memory 350M --max-concurrent 4`,
health check `/healthz`.

### Exit codes

`explorerepo mcp` exits 0 after a clean shutdown or `--help`, 2 for a usage error (bad flag or
unexpected argument), and 128 for a setup error such as `--auth auto` without `--allow-host` or
`--allow-repo`. `--http` defaults to `$EXPLOREREPO_MCP_HTTP`.

### Resources

All calls share one HTTP client with keep-alive connections and one object store.
`--cache-dir DIR` (the cache lives in `DIR/mcp-AUTH`, so public and credentialed servers never share one;
DIR defaults to the cache directory; bounded by `EXPLOREREPO_CACHE_MAX`) or
`--no-cache` for memory only. The memory-only store is 64 MiB and shared by concurrent calls, so large
repositories or objects may fail; use a disk cache for hosted use. Resolved refs are reused for `--refs-ttl` (30s), so a run of calls
does not list them each time. At most `--max-concurrent` (8) calls run at once and the rest wait; each call
has `--timeout` (60s, queue time included), `--max-output` (200K), `--max-fetch` (256M) and
`--max-files` (20000) limits, as on the command line. `--max-request` (1M) bounds a request body.
`--max-memory` (2G) bounds the whole server's heap: above it the newest running call is cancelled
with a "memory limit exceeded" tool error. The check runs every 50 ms, so the bound is approximate:
it cancels the newest call, not necessarily the one using the most.
A panic in one call becomes a tool error and does not stop the server. Inside a call, `help`
describes only what the server offers.

## Cache and cleanup

Fetched objects and refs are cached under `$EXPLOREREPO_CACHE`, or
`os.UserCacheDir()/explorerepo` when that is unset (on macOS, `~/Library/Caches/explorerepo`).
Objects are appended to a few large segment files (`segs/`, 16 MiB each, one write per fetch) rather
than one file per object, and the cache is bounded: past `$EXPLOREREPO_CACHE_MAX` (default `1G`;
`0` disables the disk cache) or after 30 days, whole segments are dropped oldest first. The limit
is enforced after each flush, except that segments written in the last 10 minutes are kept, so the
cache can overshoot by that much; `cache gc` enforces it fully. The MCP server keeps its cache in
`DIR/mcp-<auth>` under the cache directory. Refs are
cached for 10 minutes so an agent sees a consistent snapshot across calls, and listings older than a
day are pruned. `--refresh` bypasses the ref cache, and `--no-cache` keeps everything in memory.
`explorerepo cache` shows what is stored, `cache gc` enforces the limits now, and `cache clear`
empties it. Loose-object caches from older versions are moved aside on first use and removed in the
background (or at once by `cache gc`). The only other thing written is the ssh
control socket under `$TMPDIR/explorerepo-<uid>/`, which goes away when the master idles out.

## Development

```sh
make test                         # offline: builds throwaway repos with the git CLI, uses the local transport
make race
make live                         # EXPLOREREPO_LIVE=1: octocat/Hello-World and golang/go over the default transport (HTTPS)
scripts/probe.sh ssh octocat/Hello-World.git
```

## Out of scope

SHA-256 repositories; protocol v0 servers; OAuth or device-flow login (credentials come from
tokens, netrc or a git credential helper); Git LFS content (pointer files are shown as-is); `refs/replace/*`
replacements (git applies them locally, but the server sends the real objects); path-limited `log`;
a background daemon; FUSE/NFS mounts; writing or pushing anything; process substitution, background
jobs, and real program execution inside the shell.
