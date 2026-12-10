package builtins

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/autowert66/explorerepo/internal/color"
	"github.com/autowert66/explorerepo/internal/store"
)

// Styler styles output for a terminal; see package color.
type Styler = color.Styler

// HelpStyled styles the text Help(args) returned. Errors and the agents line,
// which is meant to be copied into a file, stay plain.
func HelpStyled(s Styler, args []string, text string, ok bool) string {
	if !ok || len(args) > 0 && args[0] == "agents" {
		return text
	}
	return s.Help(text)
}

// Source is where explorerepo is developed and installed from.
const Source = "https://github.com/autowert66/explorerepo"

// AgentsLine is the line to add to AGENTS.md or CLAUDE.md ('help agents').
// README.md quotes it verbatim; a test keeps the two in sync.
const AgentsLine = "To read or search the source of any remote git repo (a library, a dependency, a tool you are asked about), run `explorerepo --repo ORG/REPO -c '<script>'` in your shell (it is a CLI, not an MCP tool) instead of cloning, fetching raw GitHub URLs, `gh api`, or answering from memory; " +
	"it is a read-only shell over the default branch (ls, tree, cat, head, sed -n, grep -A/-B/-C, rg, find, wc, sort, pipes, loops; " +
	"no awk). " +
	"Each call costs a network round trip, so aim for 2-3 calls: (1) orient and locate in one script, e.g. " +
	"`-c 'tree -L 2 -d; echo \"## hits\"; grep -rn -m 30 \"KEYWORD\" src --include=\"*.rs\"'`; " +
	"(2) read every relevant range at once, e.g. `-c 'sed -n \"40,120p\" src/a.rs; echo \"## b.rs\"; " +
	"grep -n -A 25 \"fn name\" src/b.rs'`; then answer. " +
	"Prefer `grep -n -A N` and `sed -n` ranges over `cat` of whole files. " +
	"`--repo` also takes gitlab.com/GROUP/REPO, gist:ID, any git URL, and `--rev TAG`; " +
	"`explorerepo help` lists everything."

// Version reports the module version stamped by the Go toolchain: the tag or
// pseudo-version for go install, a VCS pseudo-version for local builds.
func Version() string {
	return fmt.Sprintf("explorerepo %s (%s %s/%s)\n%s\n", ModuleVersion(), runtime.Version(), runtime.GOOS, runtime.GOARCH, Source)
}

// ModuleVersion is the version Version reports, without the surrounding text.
func ModuleVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

// Help returns the agent-facing manual, a topic, or a single command's entry.
// ok is false when the name is neither a topic nor a command, so the caller can
// turn the miss into a non-zero exit.
func Help(args []string) (string, bool) {
	if len(args) == 0 {
		return helpText, true
	}
	name := args[0]
	if len(args) > 1 {
		return fmt.Sprintf("help: unexpected argument %q after %q\n", args[1], name), false
	}
	switch name {
	case "repos":
		return helpRepos, true
	case "flags":
		return helpFlags, true
	case "agents":
		return AgentsLine + "\n", true
	case "about":
		return helpAbout(), true
	case "mcp":
		return helpMCP, true
	}
	if h, ok := helpDetail[name]; ok {
		return h, true
	}
	if e, ok := Lookup(name); ok {
		return fmt.Sprintf("%s: %s\nSee 'help' for the supported flags.\n", e.Name, e.Summary), true
	}
	return fmt.Sprintf("help: no such command or topic %q (topics: repos, flags, agents, about, mcp; run 'help' for the commands)\n", name), false
}

// HelpFor is Help for a session configured by cfg. A hosted session gets the
// manual without pull and a repository reference limited to HTTPS.
func HelpFor(cfg *Config, args []string) (string, bool) {
	if cfg == nil || !cfg.Hosted {
		return Help(args)
	}
	if len(args) == 0 {
		return helpIntro + CommandReference + helpHostedOutro, true
	}
	name := args[0]
	if len(args) > 1 {
		return fmt.Sprintf("help: unexpected argument %q after %q\n", args[1], name), false
	}
	switch name {
	case "repos":
		return helpHostedRepos, true
	case "pull":
		return "pull is not available in this session: it writes to the host's disk.\n", true
	case "flags", "agents", "about", "mcp":
		return fmt.Sprintf("help: no such command or topic %q (topics: repos; run 'help' for the commands)\n", name), false
	}
	if h, ok := helpDetail[name]; ok {
		return h, true
	}
	if e, ok := Lookup(name); ok {
		return fmt.Sprintf("%s: %s\nSee 'help' for the supported flags.\n", e.Name, e.Summary), true
	}
	return fmt.Sprintf("help: no such command or topic %q (topics: repos; run 'help' for the commands)\n", name), false
}

const helpHostedOutro = `Notes     Symlinks pointing outside the repo error out; cd resolves symlinks, so pwd and '..' use
          the target path; submodules are empty dirs ('not fetched'); LFS files show as pointer
          text. 'ls -l' sizes are '?' when not yet downloaded.
More      help CMD (one command's flags)   help repos (repository forms)

Examples
  ls -la; cat README.md | head -20
  find . -name '*.go' -not -path './vendor/*' | xargs grep -ln 'TODO'
  grep -rn 'func main' --include='*.go' cmd | head
  cd src && ls | wc -l
`

const helpHostedRepos = `Repository forms (the repo argument)
  owner/repo                     GitHub (github.com)
  HOST/PATH                      e.g. github.com/o/r, gitlab.com/group/sub/repo, codeberg.org/o/r
  https://HOST/PATH              any HTTPS host the server allows
  gist:ID                        GitHub gist; also gist.github.com/ID or the gist's web URL
  A trailing .git is optional. Only HTTPS repositories on hosts the server allows are available.

Hosts
  Works: GitHub and gists, GitLab, Bitbucket, Codeberg/Forgejo/Gitea, googlesource.com, and any
  server speaking Git protocol v2 with filtered fetch. Refused (no filtered fetch): git.sr.ht,
  git.kernel.org, savannah.

The rev argument
  A branch, tag (annotated tags are peeled), refs/... name, or full 40-hex commit id; the default is
  the remote HEAD. A tag wins over a branch with the same name, like git. Abbreviated ids are
  rejected. 'refs' lists what exists.
`

const helpRepos = `--repo SPEC forms
  owner/repo                     GitHub (github.com)
  HOST/PATH                      e.g. github.com/o/r, gitlab.com/group/sub/repo, codeberg.org/o/r
  https://HOST/PATH              any host; also git@HOST:PATH.git and ssh://USER@HOST[:PORT]/PATH
  gist:ID                        GitHub gist; also gist.github.com/ID or the gist's web URL
  file:///abs/path, ./path       a local repository
  A trailing .git is optional.

Hosts
  Works: GitHub and gists, GitLab, Bitbucket, Codeberg/Forgejo/Gitea, googlesource.com, and any
  server speaking Git protocol v2 with filtered fetch (git upload-pack, uploadpack.allowFilter).
  Refused (no filtered fetch): git.sr.ht, git.kernel.org, savannah. Protocol v0-only servers fail.
  To test your own host: explorerepo --repo SPEC --check (each transport, step by step).

Transport  (--transport auto|https|ssh, env EXPLOREREPO_TRANSPORT, config key transport)
  auto (default) tries HTTPS first and falls back to ssh; a spec written as git@HOST:PATH or
  ssh://... tries ssh first and falls back to HTTPS. https and ssh use only that one. ssh uses your
  ~/.ssh/config, keys and agent. --https and --no-https are aliases for --transport https / ssh.
  Gists use host gist.github.com, so a 'Host github.com' block in ~/.ssh/config does not apply.

Auth  (--auth auto|none|git, env EXPLOREREPO_AUTH, config key auth; HTTPS only)
  auto (default) sends a credential when one is found, without prompting and without running
  anything: EXPLOREREPO_TOKEN (any host); GH_TOKEN then GITHUB_TOKEN (github.com, gist.github.com);
  GITLAB_TOKEN (gitlab.com); else the host's entry in ~/.netrc ($NETRC overrides; _netrc on
  Windows). Tokens go as HTTP Basic auth, only over https and only to the repository's host;
  redirects to another host do not carry them. With none found the request is anonymous.
  none never sends a credential and never uses ssh (public repositories only; safe to hand to an
  agent). --transport ssh with --auth none is an error.
  git is auto, plus: if nothing is found and the anonymous request is refused, ask
  'git credential fill' once (no terminal prompts, 15s limit). Opt-in because a helper may show a
  keychain or GUI prompt.
  Tokens are never printed; errors name where a credential came from.

Config file  (EXPLOREREPO_CONFIG, else explorerepo/config in the user config directory)
  Lines of 'key = value' (keys: transport, auth); '#' starts a comment. Precedence: flag, then
  environment, then file, then default. A missing file is fine.

--rev REV
  A branch, tag (annotated tags are peeled), refs/... name, or full 40-hex commit OID; the
  default is the remote HEAD. A tag wins over a branch with the same name, like git.
  Abbreviated OIDs are rejected. 'refs' lists what exists.
`

const helpMCP = `explorerepo mcp: the read-only shell as a Model Context Protocol server, for chat apps and agents without a shell.

  explorerepo mcp                       stdio; the MCP client starts it (add it as a server with command 'explorerepo', args ['mcp'])
  explorerepo mcp --http [ADDR]         Streamable HTTP at --path (default /mcp), stateless, plus GET /healthz.
                                        No authentication: put it behind a gateway that provides it.

One tool, 'explore': repo (same specs as --repo, HTTPS hosts only), script (a shell script, as -c), optional rev.
It returns stdout, then stderr under '--- stderr ---', then '[exit N]' when nonzero. pull is disabled.

Policy, set by the operator and not changeable by callers
  Transport is always HTTPS; local paths, file:// and ssh are refused; an http:// URL is read over HTTPS. Hosts resolving to loopback, private,
  link-local or other non-public addresses are refused at connect time (--allow-private-network lifts this).
  An explicit port is refused unless it is 443 or named exactly (host:port) in --allow-host/--allow-repo.
  --allow-host HOST        git hosts the explore tool may read (repeatable or comma-separated)
  --allow-repo PATTERN     repositories the explore tool may read: github.com/o/r, github.com/o/*, gitlab.com/g/s/*
  --auth none|auto         none (default): public repositories only. auto: send EXPLOREREPO_TOKEN, GH_TOKEN/
                           GITHUB_TOKEN, GITLAB_TOKEN or netrc credentials to the host a call names, so it
                           needs --allow-host or --allow-repo. EXPLOREREPO_TOKEN and a netrc 'default'
                           entry go to every allowed host: prefer per-host variables and one host.
                           The git credential helper is never used.
Resources
  --cache-dir DIR | --no-cache   the cache lives in DIR/mcp-AUTH (default DIR: the cache directory).
                           --no-cache is a 64 MiB in-memory store shared by concurrent calls: large
                           repositories or objects may fail, so use a disk cache for hosted use.
  --max-memory BYTES (2G)   approximate heap limit; the newest running call is cancelled above it
  --refs-ttl DUR (30s)  --max-concurrent N (8)  --timeout DUR (60s)  --max-output BYTES (200K)
  --max-fetch BYTES (256M)  --max-files N (20000)  --max-request BYTES (1M)
HTTP address and Host header
  --http [ADDR]            ADDR is PORT, :PORT, HOST, HOST:PORT or [v6]:PORT; bare --http listens on
                           127.0.0.1:8080. The URL is printed on start.
  --trusted-host HOST      with --auth auto on a loopback listener, also accept this Host header
                           (repeatable or comma-separated). --auth none never checks the Host header,
                           so tunnels and proxies work as they are.
  --trust-any-host         with --auth auto, accept any Host header
  --no-session-id          do not answer initialize with a Mcp-Session-Id. The id is sent
                           otherwise, for clients that require one; it is never checked and no
                           state is kept, so any instance can serve any id.
  --allow-origin ORIGIN    browser origin allowed to call the endpoint, e.g. https://app.example.com
                           (repeatable or comma-separated). Off by default: a page on another
                           origin cannot read answers. '*' accepts any origin, and is refused
                           with --auth auto, where it would let any page spend the server's
                           credential on the allowed repositories.
Behind a tunnel or reverse proxy
  cloudflared tunnel --url http://127.0.0.1:8080     # in one terminal
  explorerepo mcp --http                             # in another; the tunnel's URL + /mcp is the endpoint
Env  EXPLOREREPO_MCP_AUTH  EXPLOREREPO_MCP_ALLOW_HOST  EXPLOREREPO_MCP_ALLOW_REPO  EXPLOREREPO_MCP_HTTP
     EXPLOREREPO_MCP_TRUSTED_HOST  EXPLOREREPO_MCP_ALLOW_ORIGIN
Exit 0 on clean shutdown or --help; 2 usage error; 128 setup error (e.g. --auth auto without
     --allow-host or --allow-repo)
`

const helpFlags = `Options come before the command or -c script.
  --repo SPEC       the repository; required unless EXPLOREREPO_REPO is set (see 'help repos').
  --rev REV         revision, alias --hash (see 'help repos' for the accepted forms).
  -c 'SCRIPT'       run SCRIPT as a shell script; otherwise the first non-flag argument is a
                    single command with no shell parsing.
  --refresh         ignore cached refs (refs are cached for 10 minutes).
  --no-cache        keep nothing on disk; refs are not cached.
  --no-mux          disable the ssh ControlMaster reuse (one connection per invocation).
  --transport T     auto (default), https or ssh; see 'help repos'. Env EXPLOREREPO_TRANSPORT.
  --auth A          auto (default), none or git: how HTTPS gets credentials; none is public
                    repositories only. Env EXPLOREREPO_AUTH.
  --https           alias for --transport https.
  --no-https        alias for --transport ssh.
  --max-output B    cap stdout per command, with K/M/G suffixes (default 200K).
  --max-fetch B     cap the bytes fetched into one pack (default 256M).
  --max-files N     cap the files a recursive content scan may fetch (default 20000).
  --timeout D       overall wall-clock limit (default 60s); on expiry, exit 124.
  --check           test each transport (in the order a run uses them) against SPEC step by
                    step, then exit 0 or 128.
  --color WHEN      color output for a terminal: auto (default), always, never. At a terminal it
                    styles the help, --check, ls/tree names, rg/grep matches and the log hash.
                    auto is off for pipes, agents, NO_COLOR and TERM=dumb; FORCE_COLOR forces it.
  --version         print the version and source URL, then exit.
  -h, --help [TOPIC]  print this short usage, or a topic: --help repos, --help flags, ...

Environment: see 'help about'.
`

func helpAbout() string {
	cache, err := store.DefaultDir()
	if err != nil {
		cache = "unavailable (" + err.Error() + ")"
	}
	return Version() + `
explorerepo lets an agent read or search a remote git repository without cloning it and without
a host API. It speaks Git protocol v2 over HTTPS or ssh, fetches one commit with no
trees or blobs, then only the trees and files a command touches, and runs an embedded read-only
shell over that virtual tree. Nothing on disk is written except the cache and 'pull'.
'explorerepo mcp' serves the same shell over the Model Context Protocol ('help mcp').

Cache    ` + cache + `
         (EXPLOREREPO_CACHE overrides; at most EXPLOREREPO_CACHE_MAX, default 1G, oldest dropped
         first; refs are cached for 10 minutes; 'explorerepo cache [stats|gc|clear]')
Exit     the script's status; 2 usage error or missing --repo; 124 timeout;
         127 unknown command; 128 setup error (auth, repo not found, bad --rev);
         70 internal error
Env      EXPLOREREPO_REPO default --repo, EXPLOREREPO_TRANSPORT, EXPLOREREPO_AUTH,
         EXPLOREREPO_CONFIG, HTTPS tokens (see 'help repos'), EXPLOREREPO_DEBUG=1 log requests
         to stderr, NO_COLOR disable color
`
}

var helpDetail = map[string]string{
	"pull": `pull [-f] PATH [DEST]
  Copy a file or directory of the repository to the REAL disk (the only command that writes).
  DEST defaults to ./<basename of PATH>, relative to the real working directory
  (not the virtual 'cd'). Refuses to overwrite without -f, to write .git entries, or to
  follow symlinks that leave DEST. It also refuses a DEST that is a symlink or that sits under
  one (pass the physical path instead), and never writes through a symlink already inside DEST.
  Names the filesystem resolves to an earlier entry (case or Unicode folds) are reported rather
  than silently overwritten; a submodule becomes an empty directory. Use it, then run real
  tools (rg, cargo, ...) on the copy.
`,
	"which": `which [-a] [-s] NAME...
  Print NAME for each command the shell provides. Every command here is a builtin, so there
  is no path to print. Exit status is 1 if any NAME is unknown. 'type -p NAME' and
  'command -v NAME' report the same set (bare names). Use it to check a tool exists before
  running it; do not fall back to a worse tool because the probe printed a name, not a path.
`,
	"log": `log [-n N] [--oneline] [--format FMT] [--pretty FMT] [--date MODE] [--decorate|--no-decorate] [REV]
  Commit history of REV (default: the opened revision), newest first. Whole repository, no path
  filtering. At a terminal the hash is colored and each commit is followed by its refs as git
  shows them: (HEAD -> branch, branches, remote branches, tag: name). The refs are plain text,
  not color: they appear whenever stdout is a terminal, or with --decorate, and never into a
  pipe. --no-decorate turns them off.

  --format FMT (alias --pretty=format:FMT; --pretty=tformat:FMT adds a trailing newline) prints
  one commit per FMT, the usual git placeholders: %H %h (hash), %T %t (tree), %P %p (parents),
  %an %ae %al %aN %aE %aL and %cn %ce %cl %cN %cE %cL (author/committer), %ad %aD %ar %at %ai %aI
  and %cd %cD %cr %ct %ci %cI (dates), %s %f (subject), %b %B (body), %d %D (refs), %n, %xNN,
  %%. --date MODE selects the %ad/%cd form and the default log's Date line: default, short,
  iso, iso-strict, rfc, relative, raw, unix (append -local for the machine's timezone). Unknown
  placeholders are printed verbatim, as git does; %C color directives are accepted and ignored.
  --pretty also takes oneline and medium. --no-color turns off color for this command.
`,
}

// The command reference is split so a caller that cannot run pull can leave
// its line out (see CommandReference).
const (
	helpIntro = `explorerepo: a read-only shell over one commit of a remote git repo (no clone).
Paths are inside the repo; cwd starts at /. Only the commands below exist (no real programs run).
Cost: directory listings are cheap; recursive grep/rg/find/tree fetch every file or tree
under the path - narrow with a path, --include or -g. Output is capped (default 200K).

`
	helpCmdsA = `VIEW      cat [-n -b -s -E] FILE...      head/tail [-n N|-N|-c N] [-q -v] FILE...  (tail -n +N)
          sed -n 'A,Bp' | 'Ap' | 'A,$p' | 'Nq'  FILE     wc [-l -w -c -m]    nl [-b a|t]
          stat PATH...     ls [-a -A -l -1 -R -d -F] [PATH...]     tree [-L N -d -a -F] [PATH]
FIND      find [PATH...] [-name|-iname|-path|-ipath|-regex PAT] [-type f|d|l] [-maxdepth N]
               [-mindepth N] [-prune] [! -o ( )] [-print|-print0|-exec CMD {} ;|+]
SEARCH    grep [-rRnivwxlLcohHFEGPIaqs] [-m N] [-A|-B|-C N] [-e PAT]... PATTERN [PATH...]
               [--include=G] [--exclude=G] [--exclude-dir=G]     (RE2 regex; BRE \| \( \) \+ work)
          rg [-i -s -S -l -c -w -F -v -n -N -H -I -q -o -a] [-m N] [-A|-B|-C N] [-g GLOB]...
             [-e PAT] [--hidden] PATTERN [PATH...]      rg --files [-g GLOB] [PATH...]
TEXT      sort [-r -n -u -f -s -h] [-k N[,M]] [-t C]   uniq [-c -d -u -i]   cut -d C -f LIST | -c LIST [-s]
          tr [-d -s -c] SET1 [SET2]   xargs [-n N | -I R] [-0] [-r] CMD...   basename dirname tee
REPO      refs [PREFIX]                list branches/tags (HEAD, refs/heads/, refs/tags/ by default)
          log [-n N] [--oneline] [--format FMT] [--date MODE] [REV]  history of the revision
          git log | git show REV:PATH | git ls-tree [-r -d --name-only] REV [PATH] | git rev-parse [REV]
`
	helpPull = `          pull [-f] PATH [DEST]        copy a file/dir to the real disk (see 'help pull')
`
	helpCmdsB = `SHELL     pipes, && || ; $(...), for/while/if, globs (src/*.go), redirect to /dev/null, cd, pwd, echo,
          printf, test/[ ], read. Env: $REPO $REV $COMMIT. Not available: writes, background jobs,
          process substitution, real programs.
PROBE     type NAME... | command -v NAME... | which NAME...   report the commands above as available
          (type -p/-P, type -t, type -a, command -V, which -a also work). They print the bare name,
          since these are builtins with no path. CMD --version and CMD --help print a stub.
`
	helpOutro = `Notes     Symlinks pointing outside the repo error out; cd resolves symlinks, so pwd and '..' use
          the target path; submodules are empty dirs ('not fetched'); LFS files show as pointer
          text. 'ls -l' sizes are '?' when not yet downloaded.
          At a terminal, ls/tree, rg/grep and the log hash are colored and log shows refs (see 'help log').
More      help flags (command-line options)   help repos (hosts, URL forms, private repos)
          help agents (line for AGENTS.md)     help about (version, source, cache, exit codes)

Examples
  ls -la; cat README.md | head -20
  find . -name '*.go' -not -path './vendor/*' | xargs grep -ln 'TODO'
  grep -rn 'func main' --include='*.go' cmd | head
  cd src && ls | wc -l
  pull docs ./docs-copy
`
)

const helpText = helpIntro + helpCmdsA + helpPull + helpCmdsB + helpOutro

// CommandReference lists the shell commands and their flags as 'help' does,
// without pull, which writes to the real disk.
const CommandReference = helpCmdsA + helpCmdsB
