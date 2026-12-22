package build

import (
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"errors"
	"slices"
)

const (
	lcSymtab        = 0x2
	lcDysymtab      = 0xb
	lcSegment64     = 0x19
	lcUUID          = 0x1b
	lcCodeSignature = 0x1d
)

// stableDylib makes the output of zig's linker for macOS reproducible. The
// linker leaves random bytes in the __LINKEDIT segment, between its tables and
// at the end of the indirect symbol table, and computes the UUID from data that varies. Both are covered by the
// ad-hoc signature that arm64 needs, so that is updated.
func stableDylib(b []byte) error {
	f, err := macho.NewFile(bytes.NewReader(b))
	if err != nil {
		return err
	}
	link := f.Segment("__LINKEDIT")
	if link == nil || f.Magic != macho.Magic64 || link.Offset+link.Filesz > uint64(len(b)) {
		return errors.New("unexpected layout of the macOS library")
	}
	type span struct{ from, to uint64 }
	var used []span
	var uuid []byte
	known, sig := true, uint64(0)
	var indirect []byte
	var stubs, nstubs, lazy uint64 // indexes in indirect
	use := func(offset, size uint32) { used = append(used, span{uint64(offset), uint64(offset) + uint64(size)}) }
	for _, l := range f.Loads {
		raw := l.Raw()
		if len(raw) < 16 {
			continue
		}
		u := func(i int) uint32 { return f.ByteOrder.Uint32(raw[i:]) }
		switch cmd := f.ByteOrder.Uint32(raw); cmd {
		case lcSymtab:
			use(u(8), u(12)*16)
			use(u(16), u(20))
		case lcDysymtab:
			if u(32)|u(40)|u(48)|u(64)|u(72) != 0 { // tables of old formats
				known = false
			}
			use(u(56), u(60)*4)
			if at, n := uint64(u(56)), uint64(u(60)); at+4*n <= uint64(len(b)) {
				indirect = b[at : at+4*n]
			}
		case 0x22, 0x80000022: // LC_DYLD_INFO, LC_DYLD_INFO_ONLY
			for i := 8; i < 48; i += 8 {
				use(u(i), u(i+4))
			}
		case lcCodeSignature:
			sig = uint64(u(8))
			use(u(8), u(12))
		case 0x26, 0x29, 0x2b, 0x2e, 0x80000033, 0x80000034: // others with an offset and a size
			use(u(8), u(12))
		case lcSegment64:
			for s := 72; s+80 <= len(raw); s += 80 {
				size, first := f.ByteOrder.Uint64(raw[s+40:]), uint64(u(s+68))
				switch u(s+64) & 0xff {
				case 7: // pointers for the stubs
					lazy = first
				case 8:
					stubs, nstubs = first, size/uint64(max(u(s+72), 1))
				}
			}
		case 0xc, 0xd, 0xe, 0x18 | 0x80000000, 0x1c | 0x80000000, 0x24, 0x2a, 0x32: // without data in __LINKEDIT
		case lcUUID:
			if i := bytes.Index(b, raw); i >= 0 {
				uuid = b[i+8 : i+24]
			}
		default:
			known = false
		}
	}
	var pages func() ([]byte, []byte)
	if sig != 0 {
		// Prove that the signature is understood before changing what it covers.
		if pages, err = codePages(b, sig); err != nil {
			return err
		}
		if have, want := pages(); !bytes.Equal(have, want) {
			return errors.New("the signature of the macOS library is not as expected")
		}
	}
	if known {
		slices.SortFunc(used, func(a, b span) int { return int(int64(a.from) - int64(b.from)) })
		at, end := link.Offset, link.Offset+link.Filesz
		for _, s := range append(used, span{end, end}) {
			if s.from == s.to && s.from != end {
				continue
			}
			if s.from > at && s.from <= end {
				clear(b[at:s.from])
			}
			at = max(at, s.to)
		}
	}
	// zig 0.17.1 writes no entries for local symbols, so that all others move up
	// and the end has whatever was in memory. The entries of the stubs come twice,
	// and the second time they are the last ones.
	if n := uint64(len(indirect)); nstubs > 0 && lazy >= stubs+nstubs && 4*(lazy+nstubs) == n {
		want := indirect[4*stubs : 4*(stubs+nstubs)]
		for i := 4 * (stubs + nstubs); i <= 4*lazy; i += 4 {
			if bytes.Equal(indirect[i:i+4*nstubs], want) {
				clear(indirect[i+4*nstubs:])
				break
			}
		}
	}
	if uuid != nil {
		clear(uuid)
		covered := b
		if sig != 0 {
			covered = b[:sig]
		}
		sum := sha256.Sum256(covered)
		copy(uuid, sum[:])
		uuid[6], uuid[8] = uuid[6]&0x0f|0x50, uuid[8]&0x3f|0x80 // a UUID made from a hash
	}
	if pages != nil {
		have, want := pages()
		copy(have, want)
	}
	return nil
}

// codePages returns a function that gives the page hashes stored in an ad-hoc
// signature, and what they should be.
func codePages(b []byte, sig uint64) (func() (have, want []byte), error) {
	bad := errors.New("the macOS library has an unknown kind of signature")
	be := binary.BigEndian
	if sig+20 > uint64(len(b)) || be.Uint32(b[sig:]) != 0xfade0cc0 {
		return nil, bad
	}
	n := uint64(be.Uint32(b[sig+8:]))
	if n > 16 || sig+12+8*n > uint64(len(b)) {
		return nil, bad
	}
	var dir []byte
	for i := range n {
		at := sig + uint64(be.Uint32(b[sig+12+8*i+4:]))
		if at+44 > uint64(len(b)) {
			return nil, bad
		}
		switch be.Uint32(b[at:]) {
		case 0xfade0c02: // code directory
			if dir != nil || at+uint64(be.Uint32(b[at+4:])) > uint64(len(b)) {
				return nil, bad
			}
			dir = b[at : at+uint64(be.Uint32(b[at+4:]))]
		case 0xfade0b01: // a real signature, which would become invalid
			if be.Uint32(b[at+4:]) > 8 {
				return nil, bad
			}
		}
	}
	if len(dir) < 44 || dir[36] != 32 || dir[37] != 2 || dir[39] < 12 || dir[39] > 16 { // SHA-256
		return nil, bad
	}
	hashes, slots, limit := uint64(be.Uint32(dir[16:])), uint64(be.Uint32(dir[28:])), uint64(be.Uint32(dir[32:]))
	size := uint64(1) << dir[39]
	if limit > sig || slots != (limit+size-1)/size || hashes+32*slots > uint64(len(dir)) {
		return nil, bad
	}
	return func() ([]byte, []byte) {
		var want []byte
		for i := uint64(0); i < limit; i += size {
			sum := sha256.Sum256(b[i:min(i+size, limit)])
			want = append(want, sum[:]...)
		}
		return dir[hashes : hashes+32*slots], want
	}, nil
}
