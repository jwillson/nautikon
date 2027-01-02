package seed

import (
	"encoding/binary"
	"slices"
	"strings"
)

const sector = 2048

// File is one of the files that cloud-init looks for.
type File struct {
	Name string
	Data []byte
}

// Disk returns a disk with files, in the order of their names: an ISO 9660 file
// system with the label cidata, by which cloud-init finds it. Only the standard's list
// of folders is missing, because Linux doesn't use it.
func Disk(files ...File) []byte {
	const (
		volume   = 16 // the sectors before it belong to no file system
		root     = 18
		contents = 19
	)
	folder := record("\x00", root, sector, 2)
	entries := slices.Concat(folder, record("\x01", root, sector, 2)) // the folder itself and the one above
	var data []byte
	for _, f := range files {
		entries = append(entries, record(f.Name, contents+len(data)/sector, len(f.Data), 0)...)
		data = append(data, pad(f.Data)...)
	}
	size := contents + len(data)/sector
	return slices.Concat(
		make([]byte, volume*sector),
		pad(slices.Concat(
			[]byte("\x01CD001\x01\x00"),
			spaces("", 32), spaces("cidata", 32), make([]byte, 8),
			both32(size), make([]byte, 32),
			both16(1), both16(1), both16(sector), // the first disk of one
			make([]byte, 24),
			folder,
			spaces("", 623), // names of people and programs
			slices.Repeat([]byte("0000000000000000\x00"), 4), // no dates
			[]byte{1},
		)),
		pad([]byte("\xffCD001\x01")),
		pad(entries),
		data,
	)
}

// record describes a file or folder. Linux takes its name as it is, without the
// version number and the capital letters of the standard.
func record(name string, at, size int, flags byte) []byte {
	r := slices.Concat(
		[]byte{0, 0}, both32(at), both32(size),
		[]byte{70, 1, 1, 0, 0, 0, 0}, // 1970-01-01, so that the same files make the same disk
		[]byte{flags, 0, 0}, both16(1),
		[]byte{byte(len(name))}, []byte(name),
	)
	r = append(r, make([]byte, len(r)%2)...)
	r[0] = byte(len(r))
	return r
}

func pad(b []byte) []byte { return slices.Concat(b, make([]byte, (sector-len(b)%sector)%sector)) }

func spaces(s string, n int) []byte { return []byte(s + strings.Repeat(" ", n-len(s))) }

// The standard wants most numbers in both byte orders.
func both16(n int) []byte {
	return binary.BigEndian.AppendUint16(binary.LittleEndian.AppendUint16(nil, uint16(n)), uint16(n))
}

func both32(n int) []byte {
	return binary.BigEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, uint32(n)), uint32(n))
}
