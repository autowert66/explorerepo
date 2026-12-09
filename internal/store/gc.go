package store

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
)

func (s *Store) stampPath() string { return filepath.Join(s.dir, "gc-stamp") }

func (s *Store) housekeepingDue() bool {
	fi, err := os.Stat(s.stampPath())
	return err != nil || time.Since(fi.ModTime()) > housekeepEvery
}

// GC drops the oldest segments until the cache fits its limit, along with
// segments older than MaxAge, stale refs and lapsed complete markers. Files
// left over from the loose-object layout are removed within a time budget, or
// entirely when full is set.
func (s *Store) GC(full bool) error { return s.gc(full, 0) }

// gc is GC except that segments written within grace are kept, and everything
// newer than the oldest such segment with them.
func (s *Store) gc(full bool, grace time.Duration) error {
	if s.dir == "" {
		return nil
	}
	// Lock order is s.mu, then the disk lock, as in flushLocked.
	s.mu.Lock()
	unlock, err := s.lockDisk()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.reload()
	var total int64
	for _, sg := range s.segs {
		total += sg.size
	}
	for len(s.segs) > 0 {
		sg := s.segs[0]
		if sg.idx == nil {
			break // never drop the active segment
		}
		old := false
		if fi, err := os.Stat(s.segPath(sg.gen, "dat")); err == nil {
			age := time.Since(fi.ModTime())
			if age < grace {
				break
			}
			old = age > MaxAge
		}
		if total <= s.diskMax && !old {
			break
		}
		sg.close()
		// The index goes first: without it the segment is dead to every
		// reader, even where an open handle keeps the data from being removed.
		os.Remove(s.segPath(sg.gen, "idx"))
		os.Remove(s.segPath(sg.gen, "dat"))
		total -= sg.size
		s.segs = s.segs[1:]
	}
	s.removeDead()
	s.reload()
	s.compactMarks()
	s.mu.Unlock()
	unlock()

	s.pruneRefs()
	stampErr := os.WriteFile(s.stampPath(), nil, 0o644)
	deadline := time.Now().Add(legacyBudget)
	if full {
		deadline = time.Time{}
	}
	s.trimLegacy(deadline)
	return stampErr
}

// removeDead deletes segment files no longer in the view: evicted data that
// could not be removed while another process had it open, abandoned unsealed
// segments, orphaned indexes and temporary files.
func (s *Store) removeDead() {
	live := map[uint32]bool{}
	for _, sg := range s.segs {
		live[sg.gen] = true
	}
	ents, _ := os.ReadDir(s.segDir())
	for _, e := range ents {
		base, ext, ok := strings.Cut(e.Name(), ".")
		g, err := strconv.ParseUint(base, 10, 32)
		if !ok || err != nil {
			continue
		}
		if ext == "idx.tmp" || !live[uint32(g)] && uint32(g) < s.maxGen {
			os.Remove(filepath.Join(s.segDir(), e.Name()))
		}
	}
}

func (s *Store) compactMarks() {
	s.loadMarks()
	var b strings.Builder
	n := 0
	for oid, g := range s.marks {
		if g < s.minValid {
			delete(s.marks, oid)
			continue
		}
		b.WriteString(oid.String() + " " + strconv.FormatUint(uint64(g), 10) + "\n")
		n++
	}
	if n == 0 {
		os.Remove(s.marksPath())
		return
	}
	tmp := s.marksPath() + ".tmp"
	if os.WriteFile(tmp, []byte(b.String()), 0o644) == nil {
		if os.Rename(tmp, s.marksPath()) != nil {
			os.Remove(tmp)
		}
	}
}

// pruneRefs removes ref listings long past their TTL.
func (s *Store) pruneRefs() {
	dir := filepath.Join(s.dir, "refs")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > refsMaxAge {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// ---- loose-object layout ----

// retireLegacy moves the loose objects/ and complete/ directories of earlier
// versions aside, so they stop counting as cache and can be removed in the
// background of later runs.
func (s *Store) retireLegacy() {
	for _, name := range []string{"objects", "complete"} {
		p := filepath.Join(s.dir, name)
		if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
			os.Rename(p, filepath.Join(s.dir, ".legacy-"+strconv.FormatInt(time.Now().UnixNano(), 36)+"-"+name))
		}
	}
}

func (s *Store) legacyDirs() []string {
	ents, _ := os.ReadDir(s.dir)
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".legacy-") {
			out = append(out, filepath.Join(s.dir, e.Name()))
		}
	}
	return out
}

// trimLegacy removes retired directories until deadline (zero: no limit).
func (s *Store) trimLegacy(deadline time.Time) {
	for _, d := range s.legacyDirs() {
		if !removeUntil(d, deadline) {
			return
		}
	}
}

func removeUntil(p string, deadline time.Time) bool {
	ents, _ := os.ReadDir(p)
	for _, e := range ents {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return false
		}
		c := filepath.Join(p, e.Name())
		if e.IsDir() {
			if !removeUntil(c, deadline) {
				return false
			}
		} else {
			os.Remove(c)
		}
	}
	os.Remove(p)
	return true
}

// ---- stats and clear ----

type Stats struct {
	Segments int
	Objects  int
	Bytes    int64
	MaxBytes int64
	Oldest   time.Time // write time of the oldest segment
	Refs     int
	Legacy   bool // loose objects from an earlier layout are still being removed
}

func (s *Store) Stats() Stats {
	st := Stats{MaxBytes: s.diskMax}
	if s.dir == "" {
		return st
	}
	s.mu.Lock()
	s.reload()
	for _, sg := range s.segs {
		st.Segments++
		st.Bytes += sg.size
		if sg.idx != nil {
			st.Objects += indexCount(sg.idx)
		} else {
			st.Objects += len(sg.live)
		}
	}
	if len(s.segs) > 0 {
		if fi, err := os.Stat(s.segPath(s.segs[0].gen, "dat")); err == nil {
			st.Oldest = fi.ModTime()
		}
	}
	s.mu.Unlock()
	ents, _ := os.ReadDir(filepath.Join(s.dir, "refs"))
	st.Refs = len(ents)
	st.Legacy = len(s.legacyDirs()) > 0
	return st
}

// Clear removes every cached object, ref listing and marker.
func (s *Store) Clear() error {
	if s.dir == "" {
		return nil
	}
	// Lock order is s.mu, then the disk lock, as in flushLocked.
	s.mu.Lock()
	unlock, err := s.lockDisk()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	for _, sg := range s.segs {
		sg.close()
	}
	s.segs, s.marks = nil, map[object.OID]uint32{}
	clear(s.pending)
	s.pendSize = 0
	ents, _ := os.ReadDir(s.segDir())
	for _, e := range ents {
		if e.Name() != "LOCK" {
			os.Remove(filepath.Join(s.segDir(), e.Name()))
		}
	}
	s.reload()
	s.mu.Unlock()
	unlock()
	os.RemoveAll(filepath.Join(s.dir, "refs"))
	os.Remove(s.marksPath())
	s.trimLegacy(time.Time{})
	return nil
}
