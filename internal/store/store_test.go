package store

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
)

func TestPutGetRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<20)
	small := []byte("hello world\n")
	big := bytes.Repeat([]byte("compressible "), 1000)
	for _, d := range [][]byte{small, big} {
		if err := s.Put(object.Hash(object.Blob, d), object.Blob, d); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	// fresh store (empty LRU) must read from disk
	s2, _ := openT(t, dir, 1<<20)
	for _, d := range [][]byte{small, big} {
		oid := object.Hash(object.Blob, d)
		ty, got, ok := s2.Get(oid)
		if !ok || ty != object.Blob || !bytes.Equal(got, d) {
			t.Fatalf("got %v %d bytes %v", ty, len(got), ok)
		}
		if n, ok := s2.Size(oid); !ok || n != int64(len(d)) {
			t.Fatalf("size %d %v", n, ok)
		}
	}
}

func blob(i int, n int) (object.OID, []byte) {
	d := make([]byte, n)
	r := rand.New(rand.NewPCG(uint64(i), 1))
	for j := range d {
		d[j] = byte(r.Uint32())
	}
	return object.Hash(object.Blob, d), d
}

func TestSealAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	s.segMax = 4 << 10
	for i := 0; i < 50; i++ {
		oid, d := blob(i, 1000)
		s.Put(oid, object.Blob, d)
		s.Flush()
	}
	s.Close()
	idx, _ := filepath.Glob(filepath.Join(dir, "segs", "*.idx"))
	if len(idx) < 5 {
		t.Fatalf("expected several sealed segments, got %d", len(idx))
	}
	s2, _ := openT(t, dir, 1<<10)
	for i := 0; i < 50; i++ {
		oid, d := blob(i, 1000)
		if _, got, ok := s2.Get(oid); !ok || !bytes.Equal(got, d) {
			t.Fatalf("object %d lost", i)
		}
	}
}

func TestTornTailIsIgnoredAndOverwritten(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	oid, d := blob(1, 500)
	s.Put(oid, object.Blob, d)
	s.Close()
	segs, _ := filepath.Glob(filepath.Join(dir, "segs", "*.dat"))
	f, _ := os.OpenFile(segs[0], os.O_WRONLY|os.O_APPEND, 0)
	f.Write(appendRecord(nil, oid, object.Blob, d)[:40]) // a crashed append
	f.Close()

	s2, _ := openT(t, dir, 1<<10)
	if !s2.Has(oid) {
		t.Fatal("record before the torn tail lost")
	}
	oid2, d2 := blob(2, 500)
	s2.Put(oid2, object.Blob, d2)
	s2.Close()
	s3, _ := openT(t, dir, 1<<10)
	if _, got, ok := s3.Get(oid2); !ok || !bytes.Equal(got, d2) {
		t.Fatal("append after torn tail unreadable")
	}
}

func TestCorruptRecordIsAMiss(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	oid, d := blob(1, 500)
	s.Put(oid, object.Blob, d)
	s.Close()
	segs, _ := filepath.Glob(filepath.Join(dir, "segs", "*.dat"))
	b, _ := os.ReadFile(segs[0])
	b[len(b)-1] ^= 0xff
	os.WriteFile(segs[0], b, 0o644)
	s2, _ := openT(t, dir, 1<<10)
	if _, _, ok := s2.Get(oid); ok {
		t.Fatal("corrupt payload served")
	}
}

func TestEvictionOldestFirst(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	s.segMax = 4 << 10
	s.grace = 0
	s.SetMaxBytes(16 << 10)
	for i := 0; i < 60; i++ {
		oid, d := blob(i, 1000)
		s.Put(oid, object.Blob, d)
		s.Flush()
	}
	if err := s.GC(false); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Bytes > 16<<10 {
		t.Fatalf("cache %d bytes exceeds limit", st.Bytes)
	}
	s.Close()
	s2, _ := openT(t, dir, 1<<10)
	first, _ := blob(0, 1000)
	last, _ := blob(59, 1000)
	if s2.Has(first) || !s2.Has(last) {
		t.Fatalf("want oldest evicted and newest kept: first=%v last=%v", s2.Has(first), s2.Has(last))
	}
}

func TestConcurrentStores(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := openT(t, dir, 1<<10)
			if err != nil {
				t.Error(err)
				return
			}
			s.segMax = 8 << 10
			for i := 0; i < 40; i++ {
				oid, d := blob(w*1000+i, 300)
				s.Put(oid, object.Blob, d)
				s.Flush()
			}
			s.Close()
		}()
	}
	wg.Wait()
	s, _ := openT(t, dir, 1<<10)
	for w := 0; w < 4; w++ {
		for i := 0; i < 40; i++ {
			oid, d := blob(w*1000+i, 300)
			if _, got, ok := s.Get(oid); !ok || !bytes.Equal(got, d) {
				t.Fatalf("writer %d object %d lost", w, i)
			}
		}
	}
}

func TestSeesOtherProcessWrites(t *testing.T) {
	dir := t.TempDir()
	reader, _ := openT(t, dir, 1<<10)
	writer, _ := openT(t, dir, 1<<10)
	oid, d := blob(1, 100)
	if reader.Has(oid) {
		t.Fatal("unexpected hit")
	}
	writer.Put(oid, object.Blob, d)
	writer.Flush()
	if !reader.Has(oid) {
		t.Fatal("append by another store not seen")
	}
}

func TestLegacyLayoutRetired(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "objects", "ab"), 0o755)
	os.WriteFile(filepath.Join(dir, "objects", "ab", "cd"), []byte("x"), 0o644)
	s, _ := openT(t, dir, 0)
	if _, err := os.Stat(filepath.Join(dir, "objects")); err == nil {
		t.Fatal("objects/ not retired")
	}
	if !s.Stats().Legacy {
		t.Fatal("legacy files should be reported")
	}
	s.GC(true)
	if s.Stats().Legacy {
		t.Fatal("legacy files should be gone after a full gc")
	}
}

func TestLRUEviction(t *testing.T) {
	s, _ := openT(t, "", 100)
	for i := 0; i < 10; i++ {
		d := make([]byte, 20)
		d[0] = byte(i)
		s.Put(object.Hash(object.Blob, d), object.Blob, d)
	}
	if s.size > 100 {
		t.Fatalf("size %d exceeds cap", s.size)
	}
	first := make([]byte, 20)
	if s.Has(object.Hash(object.Blob, first)) {
		t.Error("oldest entry should be evicted from a memory-only store")
	}
}

func TestRefsTTL(t *testing.T) {
	s, _ := openT(t, t.TempDir(), 0)
	s.SaveRefs("k", &RefsEntry{FetchedAt: time.Now(), Refs: []RefEntry{{Name: "HEAD"}}})
	if _, ok := s.LoadRefs("k", time.Minute); !ok {
		t.Error("fresh entry should load")
	}
	s.SaveRefs("k", &RefsEntry{FetchedAt: time.Now().Add(-time.Hour)})
	if _, ok := s.LoadRefs("k", time.Minute); ok {
		t.Error("stale entry should not load")
	}
}

func TestMemoryStoreKeepsRefs(t *testing.T) {
	s, _ := openT(t, "", 0)
	if _, ok := s.LoadRefs("k", time.Minute); ok {
		t.Fatal("empty store has no refs")
	}
	s.SaveRefs("k", &RefsEntry{FetchedAt: time.Now(), Refs: []RefEntry{{Name: "HEAD"}}})
	if e, ok := s.LoadRefs("k", time.Minute); !ok || len(e.Refs) != 1 {
		t.Error("fresh entry should load")
	}
	if _, ok := s.LoadRefs("k", -time.Second); ok {
		t.Error("expired entry should not load")
	}
	for i := 0; i < 2*maxMemRefs; i++ {
		s.SaveRefs(fmt.Sprint("key", i), &RefsEntry{FetchedAt: time.Now()})
	}
	if len(s.memRefs) > maxMemRefs {
		t.Errorf("%d ref listings kept, want at most %d", len(s.memRefs), maxMemRefs)
	}
}

// One store shared by many goroutines, as a server shares it between calls,
// with writes, reads and ref updates under the race detector.
func TestSharedStoreConcurrentUse(t *testing.T) {
	for _, dir := range []string{"", t.TempDir()} {
		mem := int64(1 << 10) // small enough to force disk reads
		if dir == "" {
			mem = 1 << 20 // a memory-only store can only serve what its LRU holds
		}
		s, _ := openT(t, dir, mem)
		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					oid, d := blob(w*1000+i, 300)
					s.Put(oid, object.Blob, d)
					if _, got, ok := s.Get(oid); !ok || !bytes.Equal(got, d) {
						t.Errorf("dir %q: writer %d object %d lost", dir, w, i)
						return
					}
					s.SaveRefs("shared", &RefsEntry{FetchedAt: time.Now()})
					s.LoadRefs("shared", time.Minute)
					if i%10 == 0 {
						s.Flush()
					}
				}
			}()
		}
		wg.Wait()
	}
}

func TestCompleteMarker(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 0)
	oid := object.Hash(object.Tree, nil)
	if s.IsComplete(oid) {
		t.Fatal("not complete yet")
	}
	s.MarkComplete(oid, 1)
	s2, _ := openT(t, dir, 0)
	if !s2.IsComplete(oid) {
		t.Fatal("marker should persist")
	}
}

func TestCompleteMarkerLapsesOnEviction(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	s.segMax = 4 << 10
	s.SetMaxBytes(12 << 10)
	tree := object.Hash(object.Tree, nil)
	s.Put(tree, object.Tree, nil)
	s.Flush()
	gen, ok := s.Gen(tree)
	if !ok {
		t.Fatal("no generation")
	}
	s.MarkComplete(tree, gen)
	for i := 0; i < 40; i++ {
		oid, d := blob(i, 1000)
		s.Put(oid, object.Blob, d)
		s.Flush()
	}
	s.GC(false)
	s.Close()
	s2, _ := openT(t, dir, 1<<10)
	if s2.IsComplete(tree) {
		t.Fatal("marker should lapse once its generation is evicted")
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1048576": 1 << 20, "512M": 512 << 20, "2G": 2 << 30, "64KiB": 64 << 10} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ParseSize("lots"); err == nil {
		t.Error("want error")
	}
}

// openT opens a store that is closed when the test ends, so no segment file
// is still open when the temporary directory is removed (Windows refuses).
func openT(t *testing.T, dir string, memMax int64) (*Store, error) {
	s, err := Open(dir, memMax)
	if err == nil {
		t.Cleanup(func() { s.Close() })
	}
	return s, err
}

func TestOpenStoreStaysBounded(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<20)
	s.segMax = 4 << 10
	s.grace = 0
	s.SetMaxBytes(16 << 10)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 200; i++ {
		d := make([]byte, 1<<10)
		for j := range d {
			d[j] = byte(rng.UintN(256))
		}
		if err := s.Put(object.Hash(object.Blob, d), object.Blob, d); err != nil {
			t.Fatal(err)
		}
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	// Without Close, the limit holds up to the active segment's slack.
	if st := s.Stats(); st.Bytes > 16<<10+8<<10 {
		t.Fatalf("cache grew to %d bytes with limit %d", st.Bytes, 16<<10)
	}
}

func TestGetDuringGC(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10) // tiny memory LRU: reads go to disk
	s.segMax = 4 << 10
	s.grace = 0
	s.SetMaxBytes(16 << 10)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			var seen []object.OID
			for i := 0; i < 150; i++ {
				d := []byte(fmt.Sprintf("%d-%d-%s", w, i, bytes.Repeat([]byte("x"), 700)))
				oid := object.Hash(object.Blob, d)
				s.Put(oid, object.Blob, d)
				seen = append(seen, oid)
				if i%5 == 0 {
					s.Flush()
				}
				for _, o := range seen[max(0, len(seen)-8):] {
					if _, got, ok := s.Get(o); ok && object.Hash(object.Blob, got) != o {
						t.Errorf("corrupt read for %s", o)
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

func TestRecentSegmentsSurviveFlushGC(t *testing.T) {
	dir := t.TempDir()
	s, _ := openT(t, dir, 1<<10)
	s.segMax = 4 << 10
	s.SetMaxBytes(8 << 10)
	var oids []object.OID
	for i := 0; i < 40; i++ {
		d := []byte(fmt.Sprintf("%d-%s", i, bytes.Repeat([]byte("y"), 1000)))
		oid := object.Hash(object.Blob, d)
		oids = append(oids, oid)
		s.Put(oid, object.Blob, d)
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range oids {
		if _, _, ok := s.Get(o); !ok {
			t.Fatalf("recently written object %s was evicted within the grace window", o)
		}
	}
	// An explicit GC ignores the window and enforces the limit.
	if err := s.GC(false); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Bytes > 8<<10+4<<10 {
		t.Fatalf("explicit GC left %d bytes", st.Bytes)
	}
}
