package heic

import "encoding/binary"

// whole reports whether no part of the file is missing. ImageIO calls a cut
// photo complete and draws the missing picture white, so it cannot be asked.
func whole(data []byte) bool {
	return boxes(data, func(kind string, body []byte) bool {
		// meta's boxes follow 4 bytes of version and flags.
		return kind != "meta" || len(body) >= 4 && boxes(body[4:], func(kind string, body []byte) bool {
			return kind != "iloc" || itemsWithin(body, uint64(len(data)))
		})
	})
}

// boxes calls ok for each ISO box in data, and reports whether all passed and
// the last one ends where data does.
func boxes(data []byte, ok func(kind string, body []byte) bool) bool {
	for len(data) > 0 {
		if len(data) < 8 {
			// Zero padding cannot stand for anything lost.
			return string(data) == "\x00\x00\x00\x00\x00\x00\x00"[:len(data)]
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

// itemsWithin reports whether every item that the iloc box places in the file
// ends within its n bytes. An mdat that runs to the end of the file has no size
// to fall short of, and a file cut between two boxes leaves none unfinished.
func itemsWithin(iloc []byte, n uint64) bool {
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
		return false
	}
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
			if method == 0 && !elsewhere && (base > n || offset > n-base || length > n-base-offset) {
				return false
			}
		}
	}
	return !short
}
