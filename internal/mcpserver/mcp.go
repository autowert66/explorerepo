package mcpserver

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/autowert66/explorerepo/internal/builtins"
)

// ToolName is the single tool the server offers.
const ToolName = "explore"

const instructions = "Use the explore tool to read or search the source of a remote git repository (a library, a dependency, a tool you are asked about) without cloning it: pass the repository and a short shell script (ls, cat, grep -rn, sed -n 'A,Bp', git log ...). Batch several commands in one script and separate their output with echo; the tool description lists the commands."

// toolIntro is written for a model that has seen nothing else: what the tool
// is, how to name a repository and how results look.
const toolIntro = "Read, search and explore a remote git repository without cloning it. The script runs in a read-only, POSIX-like shell over the file tree of ONE commit (the repository's default branch unless rev is given). Nothing is cloned or written; files are fetched lazily, only as commands touch them. Use it to read source code, search it, list files and inspect the history of a repository.\n" +
	"\n" +
	"Arguments\n" +
	"  repo    required. owner/repo (GitHub), HOST/PATH (gitlab.com/group/sub/repo, codeberg.org/owner/repo), an https URL, or gist:ID. A trailing .git is optional. Only HTTPS hosts the server allows can be reached.\n" +
	"  script  required. A shell script, e.g. 'ls; cat README.md | head -40'.\n" +
	"  rev     optional. Branch, tag, refs/... name or a full 40-hex commit id. Default: the repository's HEAD.\n" +
	"\n" +
	"The result is the script's stdout, then its stderr under a '--- stderr ---' line if it wrote any, then '[exit N]' if the status was not 0. Output is capped, so narrow searches. Paths are inside the repository and the working directory starts at /. Only the commands below exist; no real programs run.\n" +
	"\n" +
	"Commands\n" +
	""

// toolTips closes the description with how to use the tool economically.
const toolTips = "\n" +
	"Tips\n" +
	"- Every call costs a network round trip: batch commands into one script and label the parts, e.g. 'tree -L 2 -d; echo \"## hits\"; grep -rn -m 30 \"NAME\" src --include=\"*.go\"'.\n" +
	"- Orient first (ls, tree -L 2, cat README.md), then read exactly the ranges you need with sed -n 'A,Bp' FILE or grep -n -A 20 PATTERN FILE rather than whole large files.\n" +
	"- Recursive grep/rg/find/tree fetch every file or tree under the path: narrow them with a path, --include or -g.\n" +
	"- 'refs' lists branches and tags; 'log -n 20 --oneline' shows history; 'git show REV:PATH' reads a file at another revision.\n" +
	"- Run the script 'help' for the full manual, or 'help CMD' for one command's flags. The pull command is not available here.\n" +
	""

// toolDescription is the intro, the shell's own command reference and the tips.
var toolDescription = toolIntro + builtins.CommandReference + toolTips

// MCP returns the protocol server: it offers the explore tool and delegates
// every call to s. version is reported to clients.
func (s *Server) MCP(version string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "explorerepo", Version: version}, &mcp.ServerOptions{Instructions: instructions})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolName,
		Title:       "Explore a remote git repository",
		Description: toolDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(false), IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, any, error) {
		res := s.Explore(ctx, in)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res.Text}}, IsError: res.IsError}, nil, nil
	})
	return srv
}

func boolPtr(b bool) *bool { return &b }

// HandlerOptions configures Handler.
type HandlerOptions struct {
	// Path is where the MCP endpoint listens; GET /healthz is always served.
	Path string
	// MaxBody bounds a request body.
	MaxBody int64
	// Host decides which Host headers are accepted.
	Host HostCheck
	// CORS decides which browser origins may read the answers.
	CORS CORS
	// SessionID mints a session id on initialize, for clients that require
	// one. Nothing is stored, so any instance can serve any id.
	SessionID bool
	// Logf reports policy refusals; nil is silent.
	Logf func(string, ...any)
}

// Handler serves the protocol over Streamable HTTP at o.Path, statelessly: no
// session is kept between requests, so any number of server processes can sit
// behind a load balancer. It also answers GET /healthz.
func Handler(srv *mcp.Server, o HandlerOptions) http.Handler {
	var h http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: o.MaxBody,
		// The SDK's own Host check has no way to name extra hosts or to
		// explain a refusal, so o.Host does it instead.
		DisableLocalhostProtection: true,
	})
	if o.SessionID {
		h = sessionID(h, o.MaxBody)
	}
	mux := http.NewServeMux()
	mux.Handle(o.Path, o.Host.wrap(o.CORS.wrap(h, o.Logf), o.Logf))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok"))
	})
	return mux
}
