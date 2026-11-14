package store

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"slices"

	"github.com/autowert66/explorerepo/internal/object"
)

// A segment is an append-only file of object records:
//
//	crc32c u32 | oid [20] | type u8 | flags u8 | rawLen u32 | storedLen u32 | payload
//
// The CRC covers everything after itself, so a reader that races a writer, or
// finds a torn tail after a crash, sees a bad record instead of bad data.
// A sealed segment has a sorted .idx beside it; the active (newest) one is
// indexed by scanning it.

const (
	recHdr   = 34
	flagZlib = 1
	maxRaw   = 1 << 30

	idxMagic = "ERX1"
	idxHead  = 8 + 256*4
	idxEntry = 38 // oid[20] | off u64 | stored u32 | raw u32 | type u8 | flags u8
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type loc struct {
	off    int64
	stored uint32
	raw    uint32
	typ    object.Type
	flags  byte
}

// appendRecord encodes one object. Payloads are zlib-compressed only when that
// makes them smaller: most trees and small files gain nothing from it.
func appendRecord(buf []byte, oid object.OID, t object.Type, data []byte) []byte {
	payload, flags := data, byte(0)
	if len(data) >= 64 {
		var z bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&z, zlib.BestSpeed)
		zw.Write(data)
		zw.Close()
		if z.Len() < len(data) {
			payload, flags = z.Bytes(), flagZlib
		}
	}
	start := len(buf)
	buf = append(buf, 0, 0, 0, 0)
	buf = append(buf, oid[:]...)
	buf = append(buf, byte(t), flags)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(data)))
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(payload)))
	buf = append(buf, payload...)
	binary.BigEndian.PutUint32(buf[start:], crc32.Checksum(buf[start+4:], castagnoli))
	return buf
}

func parseHeader(h []byte) (object.OID, loc, bool) {
	var oid object.OID
	copy(oid[:], h[4:24])
	l := loc{
		typ:    object.Type(h[24]),
		flags:  h[25],
		raw:    binary.BigEndian.Uint32(h[26:]),
		stored: binary.BigEndian.Uint32(h[30:]),
	}
	ok := l.typ >= object.Commit && l.typ <= object.Tag && l.flags <= flagZlib &&
		l.raw <= maxRaw && l.stored <= maxRaw && (l.flags == flagZlib || l.stored == l.raw)
	return oid, l, ok
}

// scanSegment indexes the records of f from offset from into m and returns
// the end of the last well-formed record. Payload CRCs are checked on read,
// not here, so the scan only reads headers' worth of work per record.
func scanSegment(f *os.File, from int64, m map[object.OID]loc) (int64, error) {
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return from, err
	}
	br := bufio.NewReaderSize(f, 1<<20)
	off := from
	var h [recHdr]byte
	for {
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return off, nil
		}
		oid, l, ok := parseHeader(h[:])
		if !ok {
			return off, nil
		}
		if n, _ := br.Discard(int(l.stored)); n != int(l.stored) {
			return off, nil
		}
		l.off = off
		m[oid] = l
		off += recHdr + int64(l.stored)
	}
}

var errCorrupt = errors.New("store: corrupt record")

// readRecord reads and verifies the record at l, which must hold oid.
func readRecord(f *os.File, oid object.OID, l loc) ([]byte, error) {
	buf := make([]byte, recHdr+int(l.stored))
	if _, err := f.ReadAt(buf, l.off); err != nil {
		return nil, err
	}
	if crc32.Checksum(buf[4:], castagnoli) != binary.BigEndian.Uint32(buf) || !bytes.Equal(buf[4:24], oid[:]) {
		return nil, errCorrupt
	}
	payload := buf[recHdr:]
	if l.flags&flagZlib == 0 {
		return payload, nil
	}
	zr, err := zlib.NewReader(bytes.NewReader(payload))
	if err != nil {
		return nil, errCorrupt
	}
	data := make([]byte, l.raw)
	if _, err := io.ReadFull(zr, data); err != nil {
		return nil, errCorrupt
	}
	return data, nil
}

// buildIndex serializes m as a sorted index with a first-byte fanout table and
// a trailing CRC.
func buildIndex(m map[object.OID]loc) []byte {
	oids := make([]object.OID, 0, len(m))
	for o := range m {
		oids = append(oids, o)
	}
	slices.SortFunc(oids, func(a, b object.OID) int { return bytes.Compare(a[:], b[:]) })
	b := make([]byte, 0, idxHead+len(oids)*idxEntry+4)
	b = append(b, idxMagic...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(oids)))
	var fan [256]uint32
	for _, o := range oids {
		fan[o[0]]++
	}
	var sum uint32
	for _, n := range fan {
		sum += n
		b = binary.BigEndian.AppendUint32(b, sum)
	}
	for _, o := range oids {
		l := m[o]
		b = append(b, o[:]...)
		b = binary.BigEndian.AppendUint64(b, uint64(l.off))
		b = binary.BigEndian.AppendUint32(b, l.stored)
		b = binary.BigEndian.AppendUint32(b, l.raw)
		b = append(b, byte(l.typ), l.flags)
	}
	return binary.BigEndian.AppendUint32(b, crc32.Checksum(b, castagnoli))
}

func validIndex(b []byte) bool {
	if len(b) < idxHead+4 || string(b[:4]) != idxMagic {
		return false
	}
	n := int(binary.BigEndian.Uint32(b[4:]))
	return len(b) == idxHead+n*idxEntry+4 &&
		crc32.Checksum(b[:len(b)-4], castagnoli) == binary.BigEndian.Uint32(b[len(b)-4:])
}

func indexCount(b []byte) int { return int(binary.BigEndian.Uint32(b[4:])) }

func indexLookup(b []byte, oid object.OID) (loc, bool) {
	fan := func(i int) int { return int(binary.BigEndian.Uint32(b[8+4*i:])) }
	lo, hi := 0, fan(int(oid[0]))
	if oid[0] > 0 {
		lo = fan(int(oid[0]) - 1)
	}
	for lo < hi {
		mid := (lo + hi) / 2
		e := b[idxHead+mid*idxEntry:]
		switch c := bytes.Compare(e[:20], oid[:]); {
		case c == 0:
			return loc{
				off:    int64(binary.BigEndian.Uint64(e[20:])),
				stored: binary.BigEndian.Uint32(e[28:]),
				raw:    binary.BigEndian.Uint32(e[32:]),
				typ:    object.Type(e[36]),
				flags:  e[37],
			}, true
		case c < 0:
			lo = mid + 1
		default:
			hi = mid
		}
	}
	return loc{}, false
}
