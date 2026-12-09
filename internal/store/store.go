// Package store is a content-addressed object cache: an in-memory LRU in front
// of an on-disk log of segment files, plus a small TTL'd ref cache.
//
// Objects are appended to the newest segment in one write per fetch, under a
// file lock shared by every explorerepo process using the directory. Full
// segments are sealed with a sorted index. The disk cache is bounded: once it
// exceeds its size limit, whole segments are dropped oldest first. The limit is
// enforced after every Flush, so a store kept open for a long time stays
// bounded without being closed; segments written in the last 10 minutes are
// kept, so the cache may overshoot by that much until a full collection such
// as 'cache gc'. The MCP server keeps its store in a mcp-<auth> subdirectory.
package store

import (
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
)

const (
	// DefaultMaxBytes bounds the disk cache unless $EXPLOREREPO_CACHE_MAX says otherwise.
	DefaultMaxBytes = 1 << 30
	// MaxAge drops sealed segments that have not been written for this long.
	MaxAge = 30 * 24 * time.Hour

	defaultSegMax  = 16 << 20
	pendingMax     = 8 << 20
	refsMaxAge     = 24 * time.Hour
	housekeepEvery = 24 * time.Hour
	legacyBudget   = 200 * time.Millisecond

	// gcGrace protects recently written segments from the collection that
	// Flush and Close run. A fetch in progress flushes in chunks and may still
	// need the segment it just sealed, or one holding a delta base of a thin
	// pack, so the cache may overshoot its limit by what was written within
	// this window. An explicit GC call ignores it.
	gcGrace = 10 * time.Minute
	// gcBackoff is how long a failed collection started by Flush is not retried.
	gcBackoff = 10 * time.Minute
)

type memEntry struct {
	oid  object.OID
	typ  object.Type
	data []byte
}

type segment struct {
	gen  uint32
	size int64
	idx  []byte             // sealed: the loaded .idx
	live map[object.OID]loc // active: records scanned so far
	end  int64              // active: end of the last well-formed record
	f    *os.File           // read handle, opened on first use
}

type Store struct {
	dir string // "" = memory only

	mu       sync.Mutex
	lru      *list.List
	items    map[object.OID]*list.Element
	size     int64
	max      int64
	complete map[object.OID]bool

	segMax   int64
	diskMax  int64
	segs     []*segment    // ascending gen; the last may be active
	maxGen   uint32        // highest generation seen on disk
	minValid uint32        // oldest generation with no evicted segment after it
	grace    time.Duration // sealed segments written within this are not evicted by Flush or Close
	gcBusy   atomic.Bool   // a maybeGC is running
	gcRetry  atomic.Int64  // unix nanos before which a failed maybeGC is not retried
	closed   atomic.Bool
	pending  map[object.OID]memEntry
	pendSize int64
	marks    map[object.OID]uint32 // complete.log, loaded on first use
	memRefs  map[string]*RefsEntry // ref listings of a memory-only store
}

// DefaultDir returns the cache directory honoring $EXPLOREREPO_CACHE.
func DefaultDir() (string, error) {
	if d := os.Getenv("EXPLOREREPO_CACHE"); d != "" {
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "explorerepo"), nil
}

// DefaultMax returns the disk cache limit honoring $EXPLOREREPO_CACHE_MAX
// (bytes, or a number with a K, M or G suffix). 0 disables the disk cache.
func DefaultMax() (int64, error) {
	v := strings.TrimSpace(os.Getenv("EXPLOREREPO_CACHE_MAX"))
	if v == "" {
		return DefaultMaxBytes, nil
	}
	return ParseSize(v)
}

// ParseSize parses a byte count such as 512M, 2G or 1048576.
func ParseSize(v string) (int64, error) {
	s := strings.TrimSuffix(strings.TrimSuffix(strings.ToUpper(v), "B"), "I")
	mul := int64(1)
	if s != "" {
		switch s[len(s)-1] {
		case 'K':
			mul = 1 << 10
		case 'M':
			mul = 1 << 20
		case 'G':
			mul = 1 << 30
		}
		if mul > 1 {
			s = s[:len(s)-1]
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", v)
	}
	return n * mul, nil
}

// Open creates a store rooted at dir (memory-only if dir is empty).
func Open(dir string, memMax int64) (*Store, error) {
	if memMax <= 0 {
		memMax = 64 << 20
	}
	s := &Store{dir: dir, lru: list.New(), items: map[object.OID]*list.Element{}, max: memMax,
		complete: map[object.OID]bool{}, segMax: defaultSegMax, diskMax: DefaultMaxBytes,
		pending: map[object.OID]memEntry{}, grace: gcGrace}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(s.segDir(), 0o755); err != nil {
		return nil, err
	}
	s.retireLegacy()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reload()
	return s, nil
}

// SetMaxBytes sets the disk cache limit enforced on Flush, Close and GC.
func (s *Store) SetMaxBytes(n int64) { s.diskMax = n }

func (s *Store) segDir() string { return filepath.Join(s.dir, "segs") }

func (s *Store) segPath(gen uint32, ext string) string {
	return filepath.Join(s.segDir(), fmt.Sprintf("%08d.%s", gen, ext))
}

// ---- memory LRU ----

func (s *Store) remember(oid object.OID, t object.Type, data []byte) {
	if int64(len(data)) > s.max/4 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[oid]; ok {
		s.lru.MoveToFront(el)
		return
	}
	s.items[oid] = s.lru.PushFront(&memEntry{oid, t, data})
	s.size += int64(len(data))
	for s.size > s.max {
		el := s.lru.Back()
		e := el.Value.(*memEntry)
		s.lru.Remove(el)
		delete(s.items, e.oid)
		s.size -= int64(len(e.data))
	}
}

func (s *Store) fromMem(oid object.OID) (*memEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[oid]; ok {
		s.lru.MoveToFront(el)
		return el.Value.(*memEntry), true
	}
	if e, ok := s.pending[oid]; ok {
		return &e, true
	}
	return nil, false
}

// ---- segment view ----

// reload re-reads the segment directory, keeping already loaded segments.
func (s *Store) reload() {
	ents, err := os.ReadDir(s.segDir())
	if err != nil {
		return
	}
	dats, idxs := map[uint32]int64{}, map[uint32]bool{}
	for _, e := range ents {
		base, ext, ok := strings.Cut(e.Name(), ".")
		g, err := strconv.ParseUint(base, 10, 32)
		if !ok || err != nil {
			continue
		}
		gen := uint32(g)
		s.maxGen = max(s.maxGen, gen)
		switch ext {
		case "dat":
			if fi, err := e.Info(); err == nil {
				dats[gen] = fi.Size()
			}
		case "idx":
			idxs[gen] = true
		}
	}
	old := map[uint32]*segment{}
	for _, sg := range s.segs {
		old[sg.gen] = sg
	}
	var top uint32
	for g := range dats {
		top = max(top, g)
	}
	var segs []*segment
	for g, size := range dats {
		sg := old[g]
		delete(old, g)
		switch {
		case idxs[g]:
			if sg == nil || sg.idx == nil {
				b, err := os.ReadFile(s.segPath(g, "idx"))
				if err != nil || !validIndex(b) {
					sg.close()
					continue
				}
				if sg == nil {
					sg = &segment{gen: g}
				}
				sg.idx, sg.live = b, nil
			}
		case g == top:
			if sg == nil {
				sg = &segment{gen: g, live: map[object.OID]loc{}}
			}
			if size > sg.end {
				s.scanActive(sg)
			}
		default:
			// An unsealed segment that is not the newest was abandoned or evicted.
			sg.close()
			continue
		}
		sg.size = size
		segs = append(segs, sg)
	}
	for _, sg := range old {
		sg.close()
	}
	slices.SortFunc(segs, func(a, b *segment) int { return int(a.gen) - int(b.gen) })
	s.segs = segs
	s.minValid = 0
	for i := len(segs) - 1; i >= 0; i-- {
		s.minValid = segs[i].gen
		if i > 0 && segs[i-1].gen != segs[i].gen-1 {
			break
		}
	}
	if len(segs) == 0 {
		s.minValid = s.maxGen + 1
	}
}

func (s *Store) scanActive(sg *segment) {
	f, err := sg.file(s)
	if err != nil {
		return
	}
	if end, err := scanSegment(f, sg.end, sg.live); err == nil {
		sg.end = end
	}
}

func (sg *segment) file(s *Store) (*os.File, error) {
	if sg.f == nil {
		f, err := os.Open(s.segPath(sg.gen, "dat"))
		if err != nil {
			return nil, err
		}
		sg.f = f
	}
	return sg.f, nil
}

func (sg *segment) close() {
	if sg != nil && sg.f != nil {
		sg.f.Close()
		sg.f = nil
	}
}

func (sg *segment) lookup(oid object.OID) (loc, bool) {
	if sg.idx != nil {
		return indexLookup(sg.idx, oid)
	}
	l, ok := sg.live[oid]
	return l, ok
}

// find locates oid on disk. On a miss it picks up records other processes
// appended since the view was loaded, so it never reports a stale miss.
func (s *Store) find(oid object.OID) (*segment, loc, bool) {
	for i := len(s.segs) - 1; i >= 0; i-- {
		if l, ok := s.segs[i].lookup(oid); ok {
			return s.segs[i], l, true
		}
	}
	if !s.refresh() {
		return nil, loc{}, false
	}
	for i := len(s.segs) - 1; i >= 0; i-- {
		if l, ok := s.segs[i].lookup(oid); ok {
			return s.segs[i], l, true
		}
	}
	return nil, loc{}, false
}

// refresh reports whether the on-disk state moved since the view was loaded.
func (s *Store) refresh() bool {
	if _, err := os.Stat(s.segPath(s.maxGen+1, "dat")); err == nil {
		s.reload()
		return true
	}
	if len(s.segs) == 0 {
		return false
	}
	act := s.segs[len(s.segs)-1]
	if act.idx != nil {
		return false
	}
	fi, err := os.Stat(s.segPath(act.gen, "dat"))
	if err != nil {
		s.reload()
		return true
	}
	if fi.Size() == act.end {
		return false
	}
	if _, err := os.Stat(s.segPath(act.gen, "idx")); err == nil {
		s.reload()
		return true
	}
	before := act.end
	s.scanActive(act)
	act.size = fi.Size()
	return act.end != before
}

func (s *Store) readDisk(oid object.OID) (object.Type, []byte, bool) {
	s.mu.Lock()
	sg, l, ok := s.find(oid)
	var f *os.File
	if ok {
		f, _ = sg.file(s)
	}
	s.mu.Unlock()
	if f == nil {
		return 0, nil, false
	}
	data, err := readRecord(f, oid, l)
	if err != nil {
		return 0, nil, false
	}
	return l.typ, data, true
}

// ---- objects ----

// Get returns the object if cached. The returned slice must not be modified.
func (s *Store) Get(oid object.OID) (object.Type, []byte, bool) {
	if e, ok := s.fromMem(oid); ok {
		return e.typ, e.data, true
	}
	if s.dir == "" {
		return 0, nil, false
	}
	t, data, ok := s.readDisk(oid)
	if ok {
		s.remember(oid, t, data)
	}
	return t, data, ok
}

// Has reports whether the object is cached, without reading it.
func (s *Store) Has(oid object.OID) bool {
	_, ok := s.locate(oid)
	return ok
}

// Size returns the size of a cached object without reading it.
func (s *Store) Size(oid object.OID) (int64, bool) {
	return s.locate(oid)
}

func (s *Store) locate(oid object.OID) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[oid]; ok {
		return int64(len(el.Value.(*memEntry).data)), true
	}
	if e, ok := s.pending[oid]; ok {
		return int64(len(e.data)), true
	}
	if s.dir == "" {
		return 0, false
	}
	_, l, ok := s.find(oid)
	return int64(l.raw), ok
}

// Gen returns the generation of the segment holding oid, after Flush. A
// memory-only store reports generation 0 for every cached object.
func (s *Store) Gen(oid object.OID) (uint32, bool) {
	if s.dir == "" {
		return 0, s.Has(oid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sg, _, ok := s.find(oid)
	if !ok {
		return 0, false
	}
	return sg.gen, true
}

// Put stores an object (caller guarantees oid == hash(type,data)). It is
// written to disk on the next Flush.
func (s *Store) Put(oid object.OID, t object.Type, data []byte) error {
	s.remember(oid, t, data)
	if s.dir == "" || len(data) > maxRaw {
		return nil
	}
	s.mu.Lock()
	if _, ok := s.pending[oid]; ok {
		s.mu.Unlock()
		return nil
	}
	// Only the loaded view is consulted: every object of a fresh pack is a
	// miss, and flushLocked drops what other processes wrote meanwhile.
	for _, sg := range s.segs {
		if _, ok := sg.lookup(oid); ok {
			s.mu.Unlock()
			return nil
		}
	}
	s.pending[oid] = memEntry{oid, t, data}
	s.pendSize += int64(len(data))
	if s.pendSize < pendingMax {
		s.mu.Unlock()
		return nil
	}
	err := s.flushLocked()
	s.mu.Unlock()
	return err
}

// Flush appends pending objects to the active segment in one write. A
// long-lived store also enforces its size limit and runs due housekeeping
// here, since it may never be closed.
func (s *Store) Flush() error {
	s.mu.Lock()
	err := s.flushLocked()
	s.mu.Unlock()
	s.maybeGC()
	return err
}

// maybeGC runs GC when the disk cache exceeds its limit with a sealed segment
// left to drop, or when periodic housekeeping is due. It must be called
// without s.mu held. Only one collection runs at a time; a caller that finds
// one in progress returns at once. Readers are held off only for the brief
// eviction step inside GC, never for the file removal and ref pruning.
func (s *Store) maybeGC() {
	if s.dir == "" || s.closed.Load() || !s.gcBusy.CompareAndSwap(false, true) {
		return
	}
	defer s.gcBusy.Store(false)
	s.mu.Lock()
	var total int64
	for _, sg := range s.segs {
		total += sg.size
	}
	evictable := len(s.segs) > 0 && s.segs[0].idx != nil
	s.mu.Unlock()
	if time.Now().UnixNano() < s.gcRetry.Load() {
		return
	}
	if total > s.diskMax && evictable || s.housekeepingDue() {
		if s.gc(false, s.grace) != nil {
			s.gcRetry.Store(time.Now().Add(gcBackoff).UnixNano())
		}
	}
}

func (s *Store) flushLocked() error {
	if len(s.pending) == 0 {
		return nil
	}
	unlock, err := s.lockDisk()
	if err != nil {
		return err
	}
	defer unlock()
	s.reload()

	var buf []byte
	added := map[object.OID]loc{}
	for oid, e := range s.pending {
		if _, _, ok := s.find(oid); ok {
			continue
		}
		start := len(buf)
		buf = appendRecord(buf, oid, e.typ, e.data)
		_, l, _ := parseHeader(buf[start:])
		l.off = int64(start)
		added[oid] = l
	}
	clear(s.pending)
	s.pendSize = 0
	if len(buf) == 0 {
		return nil
	}

	var act *segment
	if n := len(s.segs); n > 0 && s.segs[n-1].idx == nil && s.segs[n-1].gen == s.maxGen {
		act = s.segs[n-1]
	}
	if act != nil && act.end > 0 && act.end+int64(len(buf)) > s.segMax {
		if err := s.seal(act); err != nil {
			return err
		}
		act = nil
	}
	if act == nil {
		act = &segment{gen: s.maxGen + 1, live: map[object.OID]loc{}}
		s.maxGen = act.gen
		s.segs = append(s.segs, act)
		if len(s.segs) == 1 {
			s.minValid = act.gen
		}
	}
	w, err := os.OpenFile(s.segPath(act.gen, "dat"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer w.Close()
	// Only the lock holder writes, so bytes past the last good record are a
	// torn append from a crashed process.
	if err := w.Truncate(act.end); err != nil {
		return err
	}
	if _, err := w.WriteAt(buf, act.end); err != nil {
		return err
	}
	for oid, l := range added {
		l.off += act.end
		act.live[oid] = l
	}
	act.end += int64(len(buf))
	act.size = act.end
	if act.end >= s.segMax {
		return s.sealWith(act, w)
	}
	return nil
}

func (s *Store) seal(sg *segment) error {
	w, err := os.OpenFile(s.segPath(sg.gen, "dat"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Truncate(sg.end); err != nil {
		return err
	}
	return s.sealWith(sg, w)
}

// sealWith writes the segment's index. The data is synced first so an index
// never describes records that a crash could still lose.
func (s *Store) sealWith(sg *segment, w *os.File) error {
	if err := w.Sync(); err != nil {
		return err
	}
	idx := buildIndex(sg.live)
	tmp := s.segPath(sg.gen, "idx.tmp")
	if err := os.WriteFile(tmp, idx, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.segPath(sg.gen, "idx")); err != nil {
		os.Remove(tmp)
		return err
	}
	sg.idx, sg.live, sg.size = idx, nil, sg.end
	return nil
}

// lockDisk takes the cross-process lock on the cache directory.
func (s *Store) lockDisk() (func(), error) {
	f, err := os.OpenFile(filepath.Join(s.segDir(), "LOCK"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() { unlockFile(f); f.Close() }, nil
}

// Close flushes pending objects, enforces the size limit and does periodic
// housekeeping. The store must not be used afterwards.
func (s *Store) Close() error {
	if s.dir == "" {
		return nil
	}
	s.closed.Store(true) // stop opportunistic collection before the final one
	s.mu.Lock()
	err := s.flushLocked()
	s.mu.Unlock()
	for !s.gcBusy.CompareAndSwap(false, true) { // let a running collection finish
		time.Sleep(time.Millisecond)
	}
	defer s.gcBusy.Store(false)
	s.mu.Lock()
	var total int64
	for _, sg := range s.segs {
		total += sg.size
	}
	s.mu.Unlock()
	if total > s.diskMax || s.housekeepingDue() {
		if e := s.gc(false, s.grace); err == nil {
			err = e
		}
	} else {
		s.trimLegacy(time.Now().Add(legacyBudget))
	}
	s.mu.Lock()
	for _, sg := range s.segs {
		sg.close()
	}
	s.segs = nil
	s.mu.Unlock()
	return err
}

// ---- complete markers ----

func (s *Store) marksPath() string { return filepath.Join(s.dir, "complete.log") }

func (s *Store) loadMarks() {
	if s.marks != nil {
		return
	}
	s.marks = map[object.OID]uint32{}
	b, _ := os.ReadFile(s.marksPath())
	for _, line := range strings.Split(string(b), "\n") {
		h, g, ok := strings.Cut(line, " ")
		oid, err := object.ParseOID(h)
		gen, err2 := strconv.ParseUint(g, 10, 32)
		if ok && err == nil && err2 == nil {
			s.marks[oid] = uint32(gen)
		}
	}
}

// MarkComplete records that every tree below oid is cached, the oldest of
// them in generation gen (see Gen). The marker lapses once that generation is
// evicted.
func (s *Store) MarkComplete(oid object.OID, gen uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.complete[oid] = true
	if s.dir == "" {
		return
	}
	s.loadMarks()
	s.marks[oid] = gen
	f, err := os.OpenFile(s.marksPath(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%s %d\n", oid, gen)
	f.Close()
}

func (s *Store) IsComplete(oid object.OID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.complete[oid] {
		return true
	}
	if s.dir == "" {
		return false
	}
	s.loadMarks()
	g, ok := s.marks[oid]
	if ok && g >= s.minValid {
		s.complete[oid] = true
		return true
	}
	return false
}

// ---- refs ----

// RefsEntry is a cached ls-refs result.
type RefsEntry struct {
	FetchedAt time.Time  `json:"fetched_at"`
	Refs      []RefEntry `json:"refs"`
}

type RefEntry struct {
	Name   string `json:"name"`
	OID    string `json:"oid"`
	Peeled string `json:"peeled,omitempty"`
	Symref string `json:"symref,omitempty"`
}

func (s *Store) refsPath(key string) string { return filepath.Join(s.dir, "refs", key+".json") }

// maxMemRefs bounds the ref listings a memory-only store keeps.
const maxMemRefs = 1024

// LoadRefs returns the cached ref listing for key if it is younger than ttl.
// It is safe for concurrent use. A memory-only store keeps listings in memory
// for the life of the store.
func (s *Store) LoadRefs(key string, ttl time.Duration) (*RefsEntry, bool) {
	if s.dir == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		e, ok := s.memRefs[key]
		if !ok || time.Since(e.FetchedAt) > ttl {
			return nil, false
		}
		return e, true
	}
	b, err := os.ReadFile(s.refsPath(key))
	if err != nil {
		return nil, false
	}
	var e RefsEntry
	if json.Unmarshal(b, &e) != nil || time.Since(e.FetchedAt) > ttl {
		return nil, false
	}
	return &e, true
}

// SaveRefs records a ref listing; e must not be modified afterwards. It is
// safe for concurrent use, within and across processes: the file is replaced
// atomically.
func (s *Store) SaveRefs(key string, e *RefsEntry) error {
	if s.dir == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.memRefs == nil {
			s.memRefs = map[string]*RefsEntry{}
		}
		if _, ok := s.memRefs[key]; !ok && len(s.memRefs) >= maxMemRefs {
			stalest, at := "", time.Time{}
			for k, old := range s.memRefs {
				if stalest == "" || old.FetchedAt.Before(at) {
					stalest, at = k, old.FetchedAt
				}
			}
			delete(s.memRefs, stalest)
		}
		s.memRefs[key] = e
		return nil
	}
	dir := filepath.Dir(s.refsPath(key))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(e)
	f, err := os.CreateTemp(dir, key+".tmp*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.refsPath(key))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

var ErrNotFound = errors.New("object not found")
