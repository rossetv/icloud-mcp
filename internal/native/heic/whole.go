package heic

import (
	"bytes"
	"encoding/binary"
)

// whole reports whether no part of the picture is missing. ImageIO calls a cut
// photo complete and draws the missing picture white, so it cannot be asked.
// Where meta says where the picture's data is, that decides: some phones and
// tools add their own data after the last box. Else every box has to be whole.
func whole(data []byte) bool {
	located, missing := false, false
	walked := boxes(data, func(kind string, body []byte) bool {
		// meta's boxes follow 4 bytes of version and flags.
		return kind != "meta" || len(body) >= 4 && boxes(body[4:], func(kind string, body []byte) bool {
			if kind == "iloc" {
				all, past := itemsIn(body, uint64(len(data)))
				located, missing = located || all, missing || past
			}
			return true
		})
	})
	return !missing && (located || walked)
}

// wholeJPEG reports whether data is a JPEG that runs as far as the end of its
// main picture. It steps over each segment, a thumbnail inside one with it, and
// what follows the end is left alone: phones add their own there.
func wholeJPEG(data []byte) bool {
	if !bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
		return false
	}
	scanned := false
	for i := 2; i+1 < len(data); {
		// What is no marker is the data of a scan, or padding.
		m := data[i+1]
		if data[i] != 0xff || m == 0xff {
			i++
			continue
		}
		i += 2
		switch {
		case m == 0xd9:
			return scanned
		case m == 0xd8:
			// Another picture starts before this one ended: this one is cut.
			return false
		case m <= 0x01 || m >= 0xd0 && m <= 0xd7:
			// A stuffed byte, a restart marker and their like have no length.
		default:
			if len(data)-i < 2 {
				return false
			}
			n := int(binary.BigEndian.Uint16(data[i:]))
			if n < 2 || n > len(data)-i {
				return false
			}
			i += n
			scanned = scanned || m == 0xda
		}
	}
	return false
}

// boxes calls ok for each ISO box in data, and reports whether all passed and
// the last one ends where data does.
func boxes(data []byte, ok func(kind string, body []byte) bool) bool {
	for len(data) > 0 {
		if len(data) < 8 {
			return false
		}
		size, header := uint64(binary.BigEndian.Uint32(data)), uint64(8)
		switch size {
		case 0:
			size = uint64(len(data))
		case 1:
			if len(data) < 16 {
				return false
			}
			size, header = binary.BigEndian.Uint64(data[8:]), 16
		}
		if size < header || size > uint64(len(data)) || !ok(string(data[4:8]), data[header:size]) {
			return false
		}
		data = data[size:]
	}
	return true
}

// itemsIn reads where the iloc box places the items in the file of n bytes.
// past: one of them ends beyond it. all: it gives the whole extent of each, at
// least one of them in the file, and none is past. An mdat that runs to the end
// of the file has no size to fall short of, so only this tells that it did.
func itemsIn(iloc []byte, n uint64) (all, past bool) {
	short := false
	read := func(width int) (v uint64) {
		if width > len(iloc) {
			short, iloc = true, nil
			return 0
		}
		for _, b := range iloc[:width] {
			v = v<<8 | uint64(b)
		}
		iloc = iloc[width:]
		return v
	}
	version := read(1)
	read(3)
	sizes := read(2)
	offsetSize, lengthSize := int(sizes>>12), int(sizes>>8&15)
	baseSize, indexSize := int(sizes>>4&15), int(sizes&15)
	idSize := 2
	if version == 2 {
		idSize = 4
	}
	if version == 0 {
		indexSize = 0
	}
	if version > 2 || max(offsetSize, lengthSize, baseSize, indexSize) > 8 {
		return false, false
	}
	found, open := false, false
	for items := read(idSize); items > 0 && !short; items-- {
		read(idSize)
		var method uint64
		if version > 0 {
			method = read(2) & 15
		}
		elsewhere := read(2) != 0 // the data is in another file
		base := read(baseSize)
		extents := read(2)
		if offsetSize+lengthSize+indexSize == 0 {
			extents = min(extents, 1) // they are all the same one
		}
		for ; extents > 0 && !short; extents-- {
			read(indexSize)
			offset, length := read(offsetSize), read(lengthSize)
			// Other methods count from inside meta, which is whole by now.
			if method != 0 || elsewhere || short {
				continue
			}
			if base > n || offset > n-base || length > n-base-offset {
				return false, true
			}
			found = true
			open = open || length == 0 // all there is, however much that was
		}
	}
	return found && !open && !short, false
}
