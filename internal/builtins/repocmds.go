package builtins

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
	"github.com/autowert66/explorerepo/internal/vfs"
)

func init() {
	register("refs", "list branches and tags (refs [PREFIX])", refsCmd)
	register("log", "commit history of the current revision (no path filtering)", logCmd)
	register("git", "tiny git shim: log, show REV:PATH, ls-tree, rev-parse", gitCmd)
	register("help", "show this manual", func(ctx context.Context, env *Env, args []string) int {
		text, ok := HelpFor(env.Cfg, args)
		env.Stdout.WriteString(HelpStyled(env.Color, args, text, ok))
		if !ok {
			return ExitUsage
		}
		return ExitOK
	})
}

func refsCmd(ctx context.Context, env *Env, args []string) int {
	p, ok := env.parse("refs", args, nil, "")
	if !ok {
		return ExitUsage
	}
	prefixes := []string{"HEAD", "refs/heads/", "refs/tags/"}
	if len(p.Args) > 0 {
		prefixes = p.Args
	}
	refs, err := env.Repo.ListRefs(ctx, prefixes)
	if err != nil {
		env.PathErr("refs", "", err)
		return ExitFail
	}
	for _, r := range refs {
		if r.SymrefTarget != "" {
			env.Stdout.Printf("%s %s -> %s\n", r.OID, r.Name, r.SymrefTarget)
		} else {
			env.Stdout.Printf("%s %s\n", r.OID, r.Name)
		}
		if !r.Peeled.IsZero() {
			env.Stdout.Printf("%s %s^{}\n", r.Peeled, r.Name)
		}
	}
	return ExitOK
}

func authorName(sig string) string {
	if i := strings.LastIndex(sig, ">"); i >= 0 {
		return sig[:i+1]
	}
	return sig
}

func logCmd(ctx context.Context, env *Env, args []string) int {
	p, ok := env.parse("log", args, []Opt{
		{Short: 'n', Arg: true}, {Long: "oneline"}, {Long: "max-count", Arg: true, Key: "n"},
		{Long: "decorate"}, {Long: "no-decorate"},
		{Long: "format", Arg: true}, {Long: "pretty", Arg: true}, {Long: "date", Arg: true},
		{Long: "no-color"},
	}, "n")
	if !ok {
		return ExitUsage
	}
	n := 10
	if v := p.Val("n"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 {
			return env.usage("log", "invalid count %q", v)
		}
	}
	if len(p.Args) > 1 {
		return env.Unsupported("log", "path filtering", "log shows the history of the whole revision")
	}
	pretty, ok := env.logPretty(args)
	if !ok {
		return ExitUsage
	}
	date := logDate{mode: "default"}
	if p.Has("date") {
		if date, ok = parseLogDate(p.Val("date")); !ok {
			return env.usage("log", "unknown date format %s", p.Val("date"))
		}
	}
	if p.Has("no-color") {
		env.Color = Styler{} // git's --no-color applies to this command only
	}
	var start object.OID
	if len(p.Args) == 1 {
		oid, _, err := env.Repo.CommitTree(ctx, p.Args[0])
		if err != nil {
			env.PathErr("log", p.Args[0], err)
			return ExitFail
		}
		start = oid
	} else {
		start = env.Repo.Info().Commit
	}
	entries, err := env.Repo.Log(ctx, start, n)
	if err != nil {
		env.PathErr("log", "", err)
		return ExitFail
	}
	// Ref decorations follow git's log.decorate=auto: shown at a human
	// terminal, off for pipes and agents. --decorate / --no-decorate force it;
	// like git, the last one on the command line wins. A custom format needs
	// them too when it asks for %d or %D.
	decorate := env.Human
	for _, a := range args {
		if a == "--" {
			break
		}
		switch a {
		case "--decorate":
			decorate = true
		case "--no-decorate":
			decorate = false
		}
	}
	var dec map[object.OID][]deco
	head := ""
	if decorate || strings.Contains(pretty.tmpl, "%d") || strings.Contains(pretty.tmpl, "%D") {
		dec, head = env.decorations(ctx)
	}
	now := time.Now()
	if pretty.custom {
		for i, e := range entries {
			if i > 0 && !pretty.tformat {
				env.Stdout.WriteString("\n")
			}
			env.Stdout.WriteString(env.renderLogFormat(pretty.tmpl, logView{oid: e.OID, ci: e.Commit, dec: dec[e.OID], head: head}, date, now))
			// An empty template is suppressed entirely, as git does.
			if pretty.tformat && pretty.tmpl != "" {
				env.Stdout.WriteString("\n")
			}
		}
		return ExitOK
	}
	for i, e := range entries {
		refs := ""
		if decorate {
			refs = env.decorate(dec[e.OID], head)
		}
		if pretty.oneline {
			hash := e.OID.String()
			if pretty.abbrev {
				hash = abbrevOID(e.OID)
			}
			subj, _ := messageParts(e.Commit.Message)
			env.Stdout.WriteString(env.Color.Yellow(hash))
			env.Stdout.WriteString(refs)
			env.Stdout.Printf(" %s\n", subj)
			continue
		}
		if i > 0 {
			env.Stdout.WriteString("\n")
		}
		env.Stdout.WriteString(env.Color.Yellow("commit " + e.OID.String()))
		env.Stdout.WriteString(refs)
		env.Stdout.WriteString("\n")
		if len(e.Commit.Parents) > 1 {
			ps := make([]string, len(e.Commit.Parents))
			for j, par := range e.Commit.Parents {
				ps[j] = abbrevOID(par)
			}
			env.Stdout.Printf("Merge: %s\n", strings.Join(ps, " "))
		}
		env.Stdout.Printf("Author: %s\nDate:   %s\n", authorName(e.Commit.Author), formatLogDate(e.Commit.AuthorTime, date, now))
		if msg := strings.TrimRight(e.Commit.Message, "\n"); msg != "" {
			env.Stdout.WriteString("\n")
			for _, l := range strings.Split(msg, "\n") {
				env.Stdout.Printf("    %s\n", l)
			}
		}
	}
	return ExitOK
}

// logPrettyOpts is how --format/--pretty/--oneline resolved. git applies them
// left to right (the last one wins), and --oneline also abbreviates hashes.
type logPrettyOpts struct {
	custom  bool   // a template from --format or --pretty=format:/tformat:
	tmpl    string // the template
	tformat bool   // terminate every commit with a newline (--format, tformat:)
	oneline bool   // the oneline preset (hash, refs, subject)
	abbrev  bool   // abbreviated hash (--oneline)
}

// logPretty scans the command line for the pretty options, honoring git's
// left-to-right precedence instead of a fixed priority between them.
func (e *Env) logPretty(args []string) (logPrettyOpts, bool) {
	var o logPrettyOpts
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return o, true
		case a == "--oneline":
			o = logPrettyOpts{oneline: true, abbrev: true}
		case a == "--format":
			if i+1 < len(args) {
				i++
				o = logPrettyOpts{custom: true, tmpl: args[i], tformat: true}
			}
		case strings.HasPrefix(a, "--format="):
			o = logPrettyOpts{custom: true, tmpl: a[len("--format="):], tformat: true}
		case a == "--pretty":
			if i+1 < len(args) {
				i++
				var ok bool
				if o, ok = e.prettySpec(args[i], o.abbrev); !ok {
					return o, false
				}
			}
		case strings.HasPrefix(a, "--pretty="):
			var ok bool
			if o, ok = e.prettySpec(a[len("--pretty="):], o.abbrev); !ok {
				return o, false
			}
		}
	}
	return o, true
}

// prettySpec resolves one --pretty value. An empty value and an empty
// tformat:/format: template are accepted: git prints nothing for tformat: and
// one separator newline per commit for format:.
func (e *Env) prettySpec(v string, abbrev bool) (logPrettyOpts, bool) {
	switch {
	case v == "":
		return logPrettyOpts{custom: true, tformat: true, abbrev: abbrev}, true
	case strings.HasPrefix(v, "tformat:"):
		return logPrettyOpts{custom: true, tmpl: v[len("tformat:"):], tformat: true, abbrev: abbrev}, true
	case strings.HasPrefix(v, "format:"):
		return logPrettyOpts{custom: true, tmpl: v[len("format:"):], abbrev: abbrev}, true
	case v == "oneline":
		// Unlike the --oneline flag, the preset does not abbreviate unless
		// --oneline also appears.
		return logPrettyOpts{oneline: true, abbrev: abbrev}, true
	case v == "medium":
		return logPrettyOpts{abbrev: abbrev}, true
	}
	e.Errf("log", "invalid --pretty format: %s", v)
	return logPrettyOpts{}, false
}

// decoKind is the type of a ref shown by `log --decorate`.
type decoKind int

const (
	decoLocal decoKind = iota
	decoRemote
	decoTag
	decoHEAD
)

// deco is one ref shown after a commit hash, as in git log --decorate.
type deco struct {
	ref  string // full refname, or "HEAD"
	name string // the short name git prints
	kind decoKind
}

// decorations maps each commit to the refs that point at it, in the order git
// prints them: HEAD first, then refs by descending name. head is the branch
// HEAD resolves to, if any, so HEAD can be shown as "HEAD -> branch".
func (e *Env) decorations(ctx context.Context) (map[object.OID][]deco, string) {
	refs, err := e.Repo.ListRefs(ctx, []string{"HEAD", "refs/heads/", "refs/remotes/", "refs/tags/"})
	if err != nil {
		return nil, ""
	}
	m := map[object.OID][]deco{}
	head := ""
	for _, r := range refs {
		switch {
		case r.Name == "HEAD":
			if r.SymrefTarget != "" {
				head = r.SymrefTarget
			}
			m[r.OID] = append(m[r.OID], deco{"HEAD", "HEAD", decoHEAD})
		case strings.HasPrefix(r.Name, "refs/heads/"):
			m[r.OID] = append(m[r.OID], deco{r.Name, r.Name[len("refs/heads/"):], decoLocal})
		case strings.HasPrefix(r.Name, "refs/remotes/"):
			m[r.OID] = append(m[r.OID], deco{r.Name, r.Name[len("refs/remotes/"):], decoRemote})
		case strings.HasPrefix(r.Name, "refs/tags/"):
			oid := r.OID
			if !r.Peeled.IsZero() {
				oid = r.Peeled // an annotated tag decorates the commit it peels to
			}
			m[oid] = append(m[oid], deco{r.Name, r.Name[len("refs/tags/"):], decoTag})
		}
	}
	for _, ds := range m {
		sort.SliceStable(ds, func(i, j int) bool {
			if hi, hj := ds[i].kind == decoHEAD, ds[j].kind == decoHEAD; hi != hj {
				return hi // HEAD first
			}
			return ds[i].ref > ds[j].ref // then refs by descending name, like git
		})
	}
	return m, head
}

// decorate renders the " (HEAD -> main, origin/main, tag: v1)" suffix git shows
// after a commit hash, or "" when the commit has no refs.
func (e *Env) decorate(ds []deco, head string) string {
	inner := e.decorateInner(ds, head)
	if inner == "" {
		return ""
	}
	return e.Color.Yellow(" (") + inner + e.Color.Yellow(")")
}

// decorateInner renders the ref list without git's wrapping parentheses, as in
// the %D placeholder ("HEAD -> main, tag: v1"), or "" when the commit has no refs.
func (e *Env) decorateInner(ds []deco, head string) string {
	if len(ds) == 0 {
		return ""
	}
	current := ""
	for _, d := range ds {
		if d.kind == decoLocal && d.ref == head {
			current = d.name
		}
	}
	var b strings.Builder
	first := true
	for _, d := range ds {
		if d.kind == decoLocal && d.ref == head {
			continue // shown merged into HEAD below, as git does
		}
		if !first {
			b.WriteString(e.Color.Yellow(", "))
		}
		first = false
		switch d.kind {
		case decoHEAD:
			b.WriteString(e.Color.BoldCyan("HEAD"))
			if current != "" {
				b.WriteString(e.Color.Yellow(" -> "))
				b.WriteString(e.Color.BoldGreen(current))
			}
		case decoLocal:
			b.WriteString(e.Color.BoldGreen(d.name))
		case decoRemote:
			b.WriteString(e.Color.BoldRed(d.name))
		case decoTag:
			b.WriteString(e.Color.BoldYellow("tag: " + d.name))
		}
	}
	return b.String()
}

const gitUsage = "only these git subcommands are available: log [-n N] [--oneline] [--format FMT] [--pretty FMT] [--date MODE] [--decorate|--no-decorate], show REV:PATH, ls-tree [-r] [-d] [--name-only] REV [PATH], rev-parse [REV]"

func gitCmd(ctx context.Context, env *Env, args []string) int {
	if len(args) == 0 {
		return env.usage("git", "%s", gitUsage)
	}
	switch args[0] {
	case "log":
		return logCmd(ctx, env, args[1:])
	case "rev-parse":
		rev := "HEAD"
		if len(args) > 1 {
			rev = args[1]
		}
		oid, _, err := env.Repo.CommitTree(ctx, rev)
		if err != nil {
			env.PathErr("git rev-parse", rev, err)
			return ExitFail
		}
		env.Stdout.Printf("%s\n", oid)
		return ExitOK
	case "show":
		if len(args) != 2 || !strings.Contains(args[1], ":") {
			return env.usage("git", "show: only 'git show REV:PATH' is supported")
		}
		rev, p, _ := strings.Cut(args[1], ":")
		fsys, err := env.fsAt(ctx, rev)
		if err != nil {
			env.PathErr("git show", rev, err)
			return ExitFail
		}
		n, err := fsys.Stat(ctx, "/"+p)
		if err != nil {
			env.PathErr("git show", args[1], err)
			return ExitFail
		}
		if n.IsDir() {
			return env.lsTree(ctx, fsys, n, "", p, false, false, true)
		}
		data, err := fsys.Read(ctx, n)
		if err != nil {
			env.PathErr("git show", args[1], err)
			return ExitFail
		}
		env.Stdout.Write(data)
		return ExitOK
	case "ls-tree":
		p, ok := env.parse("git ls-tree", args[1:], []Opt{{Short: 'r'}, {Short: 'd'}, {Short: 't'}, {Long: "name-only"}}, "")
		if !ok {
			return ExitUsage
		}
		if len(p.Args) < 1 || len(p.Args) > 2 {
			return env.usage("git", "usage: git ls-tree [-r] [-d] [--name-only] REV [PATH]")
		}
		fsys, err := env.fsAt(ctx, p.Args[0])
		if err != nil {
			env.PathErr("git ls-tree", p.Args[0], err)
			return ExitFail
		}
		sub := ""
		if len(p.Args) == 2 {
			sub = p.Args[1]
		}
		n, err := fsys.Stat(ctx, "/"+sub)
		if err != nil {
			env.PathErr("git ls-tree", sub, err)
			return ExitFail
		}
		if !n.IsDir() || (sub != "" && !strings.HasSuffix(sub, "/") && !p.Has("r")) {
			env.lsTreeLine(n, strings.Trim(sub, "/"), p.Has("name-only"))
			return ExitOK
		}
		return env.lsTree(ctx, fsys, n, strings.Trim(sub, "/"), sub, p.Has("r"), p.Has("d"), p.Has("name-only"))
	}
	return env.usage("git", "%s", gitUsage)
}

// fsAt returns the filesystem for rev (the current one when rev is the opened revision).
func (e *Env) fsAt(ctx context.Context, rev string) (*vfs.FS, error) {
	oid, ci, err := e.Repo.CommitTree(ctx, rev)
	if err != nil {
		return nil, err
	}
	if oid == e.Repo.Info().Commit {
		return e.FS, nil
	}
	return vfs.NewAt(e.Repo, ci.Tree, ci.Time), nil
}

func gitTypeName(n *vfs.Node) string {
	switch {
	case n.IsDir():
		return "tree"
	case n.IsGitlink():
		return "commit"
	}
	return "blob"
}

func (e *Env) lsTreeLine(n *vfs.Node, path string, nameOnly bool) {
	if nameOnly {
		e.Stdout.Printf("%s\n", path)
		return
	}
	e.Stdout.Printf("%06o %s %s\t%s\n", n.Mode, gitTypeName(n), n.OID, path)
}

// gitTreeKey is git's tree ordering: a directory sorts as if its name ended
// in "/", so "a.txt" comes before the directory "a".
func gitTreeKey(n *vfs.Node) string {
	if n.IsDir() {
		return n.Name + "/"
	}
	return n.Name
}

func sortGitTree(nodes []*vfs.Node) {
	sort.SliceStable(nodes, func(i, j int) bool { return gitTreeKey(nodes[i]) < gitTreeKey(nodes[j]) })
}

func (e *Env) lsTree(ctx context.Context, fsys *vfs.FS, root *vfs.Node, prefix, _ string, recursive, dirsOnly, nameOnly bool) int {
	if recursive {
		if err := e.Prefetch(ctx, root, -1); err != nil {
			e.PathErr("git ls-tree", prefix, err)
			return ExitFail
		}
	}
	var rec func(n *vfs.Node, pre string) error
	rec = func(n *vfs.Node, pre string) error {
		kids, err := fsys.Children(ctx, n)
		if err != nil {
			return err
		}
		sortGitTree(kids)
		for _, k := range kids {
			p := k.Name
			if pre != "" {
				p = pre + "/" + k.Name
			}
			if k.IsDir() && recursive {
				if dirsOnly {
					e.lsTreeLine(k, p, nameOnly)
				}
				if err := rec(k, p); err != nil {
					return err
				}
				continue
			}
			if dirsOnly && !k.IsDir() {
				continue
			}
			e.lsTreeLine(k, p, nameOnly)
			if e.Stdout.Err() != nil {
				return e.Stdout.Err()
			}
		}
		return nil
	}
	if err := rec(root, prefix); err != nil {
		if e.Stdout.Err() == nil {
			e.PathErr("git ls-tree", prefix, err)
		}
		return ExitFail
	}
	return ExitOK
}

var _ = fmt.Sprintf
var _ = time.Now
