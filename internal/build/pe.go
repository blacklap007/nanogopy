package build

import (
	"bytes"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"errors"
)

// stableDLL replaces the time stamps and the build ID in a DLL, which linkers
// choose anew each time, by a hash of everything else.
func stableDLL(b []byte) error {
	f, err := pe.NewFile(bytes.NewReader(b))
	if err != nil {
		return err
	}
	var dirs []pe.DataDirectory
	opt := int(binary.LittleEndian.Uint32(b[0x3c:])) + 24 // NewFile has checked this
	switch h := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		dirs = h.DataDirectory[:h.NumberOfRvaAndSizes]
	case *pe.OptionalHeader32:
		dirs = h.DataDirectory[:h.NumberOfRvaAndSizes]
	default:
		return errors.New("DLL without optional header")
	}
	at := func(rva uint32) int { // file offset
		for _, s := range f.Sections {
			if rva >= s.VirtualAddress && rva-s.VirtualAddress < s.Size {
				return int(s.Offset + rva - s.VirtualAddress)
			}
		}
		return len(b)
	}
	var stamps, ids [][]byte
	field := func(list *[][]byte, offset, size int) {
		if offset >= 0 && offset+size <= len(b) {
			*list = append(*list, b[offset:offset+size])
		}
	}
	field(&stamps, opt-24+8, 4)
	if len(dirs) > pe.IMAGE_DIRECTORY_ENTRY_EXPORT && dirs[pe.IMAGE_DIRECTORY_ENTRY_EXPORT].Size > 0 {
		field(&stamps, at(dirs[pe.IMAGE_DIRECTORY_ENTRY_EXPORT].VirtualAddress)+4, 4)
	}
	if len(dirs) > pe.IMAGE_DIRECTORY_ENTRY_DEBUG {
		d := dirs[pe.IMAGE_DIRECTORY_ENTRY_DEBUG]
		start := at(d.VirtualAddress)
		for e := start; e+28 <= min(start+int(d.Size), len(b)); e += 28 {
			field(&stamps, e+4, 4)
			data := int(binary.LittleEndian.Uint32(b[e+24:]))
			if data+20 <= len(b) && string(b[data:data+4]) == "RSDS" {
				field(&ids, data+4, 16)
			}
		}
	}
	for _, x := range append(stamps, ids...) {
		clear(x)
	}
	clear(b[opt+64 : opt+68]) // the checksum; Windows only looks at those of drivers
	sum := sha256.Sum256(b)
	for _, x := range stamps {
		copy(x, sum[:])
	}
	for _, x := range ids {
		copy(x, sum[4:])
	}
	return nil
}
