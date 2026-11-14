package main

import (
	"fmt"
	"io"
	"time"

	"github.com/autowert66/explorerepo/internal/store"
)

// openCache opens the disk cache, or a memory-only store under --no-cache or
// EXPLOREREPO_CACHE_MAX=0.
func openCache(noCache bool) (*store.Store, error) {
	max, err := store.DefaultMax()
	if err != nil {
		return nil, fmt.Errorf("EXPLOREREPO_CACHE_MAX: %v", err)
	}
	dir := ""
	if !noCache && max > 0 {
		if dir, err = store.DefaultDir(); err != nil {
			return nil, fmt.Errorf("cache dir: %v", err)
		}
	}
	st, err := store.Open(dir, 0)
	if err != nil {
		return nil, fmt.Errorf("opening cache: %v", err)
	}
	st.SetMaxBytes(max)
	return st, nil
}

const cacheUsage = "usage: explorerepo cache [stats|gc|clear]\n"

func cacheCmd(args []string, noCache bool, stdout, stderr io.Writer) int {
	sub := "stats"
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 || sub != "stats" && sub != "gc" && sub != "clear" {
		fmt.Fprint(stderr, cacheUsage)
		return 2
	}
	dir, err := store.DefaultDir()
	if err != nil {
		fmt.Fprintf(stderr, "explorerepo: cache dir: %v\n", err)
		return exitSetup
	}
	st, err := openCache(noCache)
	if err != nil {
		fmt.Fprintf(stderr, "explorerepo: %v\n", err)
		return exitSetup
	}
	defer st.Close()
	switch sub {
	case "gc":
		err = st.GC(true)
	case "clear":
		err = st.Clear()
	}
	if err != nil {
		fmt.Fprintf(stderr, "explorerepo: cache %s: %v\n", sub, err)
		return exitSetup
	}
	s := st.Stats()
	fmt.Fprintf(stdout, "dir       %s\n", dir)
	fmt.Fprintf(stdout, "objects   %d in %d segments\n", s.Objects, s.Segments)
	fmt.Fprintf(stdout, "size      %s of %s (EXPLOREREPO_CACHE_MAX)\n", human(s.Bytes), human(s.MaxBytes))
	if !s.Oldest.IsZero() {
		fmt.Fprintf(stdout, "oldest    %s ago\n", time.Since(s.Oldest).Round(time.Minute))
	}
	fmt.Fprintf(stdout, "refs      %d repositories\n", s.Refs)
	if s.Legacy {
		fmt.Fprintln(stdout, "legacy    loose objects from an older version remain; 'explorerepo cache gc' removes them")
	}
	return 0
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}
