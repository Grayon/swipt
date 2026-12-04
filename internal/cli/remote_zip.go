package cli

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

const remoteZipRangeGap = 1 << 20

type remoteZipEntry struct {
	name           string
	method         uint16
	crc            uint32
	compressedSize uint32
	size           uint32
	mode           uint32
	offset         uint32
	end            uint32
}

type remoteZipReader struct {
	size int64
	read func(start int64, end int64, received func(int)) ([]byte, error)
}

func readRemoteZipEntries(z remoteZipReader) ([]remoteZipEntry, error) {
	tailStart := max(int64(0), z.size-22-0xffff)
	tail, err := z.read(tailStart, z.size, func(int) {})
	if err != nil {
		return nil, err
	}
	record := len(tail) - 22
	for record >= 0 && binary.LittleEndian.Uint32(tail[record:record+4]) != 0x06054b50 {
		record--
	}
	if record < 0 {
		return nil, E.New("the archive has no end of central directory record")
	}
	count := int(binary.LittleEndian.Uint16(tail[record+10 : record+12]))
	directorySize := binary.LittleEndian.Uint32(tail[record+12 : record+16])
	directoryOffset := binary.LittleEndian.Uint32(tail[record+16 : record+20])
	if directoryOffset == 0xffffffff {
		return nil, E.New("ZIP64 archives are not supported")
	}
	var directory []byte
	if int64(directoryOffset) >= tailStart {
		rel := int64(directoryOffset) - tailStart
		directory = tail[rel : rel+int64(directorySize)]
	} else {
		directory, err = z.read(int64(directoryOffset), int64(directoryOffset)+int64(directorySize), func(int) {})
		if err != nil {
			return nil, err
		}
	}
	result := make([]remoteZipEntry, 0, count)
	pos := 0
	for range count {
		if pos+46 > len(directory) || binary.LittleEndian.Uint32(directory[pos:pos+4]) != 0x02014b50 {
			return nil, E.New("the archive has a malformed central directory")
		}
		nameLen := int(binary.LittleEndian.Uint16(directory[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(directory[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(directory[pos+32 : pos+34]))
		result = append(result, remoteZipEntry{
			name:           string(directory[pos+46 : pos+46+nameLen]),
			method:         binary.LittleEndian.Uint16(directory[pos+10 : pos+12]),
			crc:            binary.LittleEndian.Uint32(directory[pos+16 : pos+20]),
			compressedSize: binary.LittleEndian.Uint32(directory[pos+20 : pos+24]),
			size:           binary.LittleEndian.Uint32(directory[pos+24 : pos+28]),
			mode:           binary.LittleEndian.Uint32(directory[pos+38:pos+42]) >> 16,
			offset:         binary.LittleEndian.Uint32(directory[pos+42 : pos+46]),
			end:            directoryOffset,
		})
		pos += 46 + nameLen + extraLen + commentLen
	}
	order := make([]int, len(result))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a int, b int) int {
		if result[a].offset < result[b].offset {
			return -1
		}
		if result[a].offset > result[b].offset {
			return 1
		}
		return 0
	})
	for i := 0; i < len(order)-1; i++ {
		result[order[i]].end = result[order[i+1]].offset
	}
	return result, nil
}

func decodeRemoteZipEntry(entry remoteZipEntry, data []byte) ([]byte, error) {
	if len(data) < 30 || binary.LittleEndian.Uint32(data[0:4]) != 0x04034b50 {
		return nil, E.New(entry.name, " has a malformed local header")
	}
	start := 30 + int(binary.LittleEndian.Uint16(data[26:28])) + int(binary.LittleEndian.Uint16(data[28:30]))
	end := start + int(entry.compressedSize)
	if end > len(data) {
		return nil, E.New(entry.name, " is corrupt")
	}
	compressed := data[start:end]
	var out []byte
	switch entry.method {
	case 0:
		out = compressed
	case 8:
		reader := flate.NewReader(bytes.NewReader(compressed))
		var err error
		out, err = io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			return nil, E.Cause(err, entry.name)
		}
	default:
		return nil, E.New(entry.name, " uses unsupported compression method ", entry.method)
	}
	if uint32(len(out)) != entry.size || crc32.ChecksumIEEE(out) != entry.crc {
		return nil, E.New(entry.name, " is corrupt")
	}
	return out, nil
}

func matchesZipEntry(filePath string, entry remoteZipEntry) ([]byte, bool) {
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(entry.size) {
		return nil, false
	}
	data, err := os.ReadFile(filePath)
	if err != nil || crc32.ChecksumIEEE(data) != entry.crc {
		return nil, false
	}
	return data, true
}

func extractRemoteZip(z remoteZipReader, directory string, localCandidates func(string) []string, progress func(int64, int64)) error {
	entries, err := readRemoteZipEntries(z)
	if err != nil {
		return err
	}
	var missing []remoteZipEntry
	for _, entry := range entries {
		file := filepath.Join(directory, filepath.FromSlash(entry.name))
		if strings.HasSuffix(entry.name, "/") {
			if err = os.MkdirAll(file, 0o755); err != nil {
				return err
			}
			continue
		}
		if err = os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		reused := false
		for _, candidate := range localCandidates(entry.name) {
			if existing, ok := matchesZipEntry(candidate, entry); ok {
				perm := fs.FileMode(entry.mode & 0o777)
				if perm == 0 {
					perm = 0o644
				}
				if err = os.WriteFile(file, existing, perm); err != nil {
					return err
				}
				if entry.mode&0o777 != 0 {
					_ = os.Chmod(file, fs.FileMode(entry.mode&0o777))
				}
				reused = true
				break
			}
		}
		if !reused {
			missing = append(missing, entry)
		}
	}
	slices.SortFunc(missing, func(a remoteZipEntry, b remoteZipEntry) int {
		if a.offset < b.offset {
			return -1
		}
		if a.offset > b.offset {
			return 1
		}
		return 0
	})
	var ranges [][]remoteZipEntry
	for _, entry := range missing {
		if len(ranges) > 0 {
			lastRange := ranges[len(ranges)-1]
			lastEntry := lastRange[len(lastRange)-1]
			if int64(entry.offset)-int64(lastEntry.end) <= remoteZipRangeGap {
				ranges[len(ranges)-1] = append(lastRange, entry)
				continue
			}
		}
		ranges = append(ranges, []remoteZipEntry{entry})
	}
	var total int64
	for _, rg := range ranges {
		total += int64(rg[len(rg)-1].end) - int64(rg[0].offset)
	}
	var received int64
	progress(received, total)
	for _, rg := range ranges {
		start := int64(rg[0].offset)
		end := int64(rg[len(rg)-1].end)
		data, readErr := z.read(start, end, func(n int) {
			received += int64(n)
			progress(received, total)
		})
		if readErr != nil {
			return readErr
		}
		for _, entry := range rg {
			relStart := int64(entry.offset) - start
			relEnd := int64(entry.end) - start
			decoded, decErr := decodeRemoteZipEntry(entry, data[relStart:relEnd])
			if decErr != nil {
				return decErr
			}
			file := filepath.Join(directory, filepath.FromSlash(entry.name))
			perm := fs.FileMode(entry.mode & 0o777)
			if perm == 0 {
				perm = 0o644
			}
			if err = os.WriteFile(file, decoded, perm); err != nil {
				return err
			}
			if entry.mode&0o777 != 0 {
				_ = os.Chmod(file, fs.FileMode(entry.mode&0o777))
			}
		}
	}
	return nil
}
