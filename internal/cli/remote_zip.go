package cli

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

const (
	remoteZipRangeGap = 32 << 10
	apkSigBlockMagic  = "APK Sig Block 42"
	apkSigSchemeV2ID  = 0x7109871a
	apkSigSchemeV3ID  = 0xf05368c0
	apkSigChunkSize   = 1 << 20
	maxLocalHeaderPad = 64
)

type remoteZipEntry struct {
	name           string
	versionNeeded  uint16
	flags          uint16
	method         uint16
	modifiedTime   uint16
	modifiedDate   uint16
	crc            uint32
	compressedSize uint32
	size           uint32
	externalAttrs  uint32
	offset         uint32
	end            uint32
}

func (e remoteZipEntry) mode() fs.FileMode {
	return fs.FileMode(e.externalAttrs >> 16)
}

type remoteZipReader struct {
	size int64
	read func(start int64, end int64, received func(int)) ([]byte, error)
}

type remoteZipMetadata struct {
	entries         []remoteZipEntry
	entriesEnd      int64
	directoryOffset uint32
	eocdOffset      int64
	trailer         []byte
	signed          bool
}

type donorZipEntry struct {
	method         uint16
	crc            uint32
	compressedSize uint32
	size           uint32
	compressed     []byte
}

type donorKey struct {
	crc  uint32
	size uint32
}

func readRemoteZipMetadata(z remoteZipReader) (remoteZipMetadata, error) {
	tailStart := max(int64(0), z.size-22-0xffff)
	tail, err := z.read(tailStart, z.size, func(int) {})
	if err != nil {
		return remoteZipMetadata{}, err
	}
	record := len(tail) - 22
	for record >= 0 && binary.LittleEndian.Uint32(tail[record:record+4]) != 0x06054b50 {
		record--
	}
	if record < 0 {
		return remoteZipMetadata{}, E.New("the archive has no end of central directory record")
	}
	eocdOffset := tailStart + int64(record)
	count := int(binary.LittleEndian.Uint16(tail[record+10 : record+12]))
	directorySize := binary.LittleEndian.Uint32(tail[record+12 : record+16])
	directoryOffset := binary.LittleEndian.Uint32(tail[record+16 : record+20])
	if directoryOffset == 0xffffffff {
		return remoteZipMetadata{}, E.New("ZIP64 archives are not supported")
	}

	trailerStart := int64(directoryOffset)
	if trailerStart < tailStart {
		prefix, readErr := z.read(max(int64(0), trailerStart-24), tailStart, func(int) {})
		if readErr != nil {
			return remoteZipMetadata{}, readErr
		}
		tailStart = max(int64(0), trailerStart-24)
		tail = append(prefix, tail...)
	} else if trailerStart-tailStart < 24 && tailStart > 0 {
		needStart := max(int64(0), trailerStart-24)
		prefix, readErr := z.read(needStart, tailStart, func(int) {})
		if readErr != nil {
			return remoteZipMetadata{}, readErr
		}
		tailStart = needStart
		tail = append(prefix, tail...)
	}

	signed := false
	entriesEnd := int64(directoryOffset)
	if int64(directoryOffset) >= 24 {
		sigFooterRel := int64(directoryOffset) - tailStart
		if sigFooterRel >= 24 && string(tail[sigFooterRel-16:sigFooterRel]) == apkSigBlockMagic {
			blockSize := binary.LittleEndian.Uint64(tail[sigFooterRel-24 : sigFooterRel-16])
			if blockSize >= 24 && uint64(directoryOffset) >= blockSize+8 {
				blockStart := int64(uint64(directoryOffset) - blockSize - 8)
				if blockStart < tailStart {
					prefix, readErr := z.read(blockStart, tailStart, func(int) {})
					if readErr != nil {
						return remoteZipMetadata{}, readErr
					}
					tailStart = blockStart
					tail = append(prefix, tail...)
				}
				if binary.LittleEndian.Uint64(tail[blockStart-tailStart:blockStart-tailStart+8]) == blockSize {
					signed = true
					entriesEnd = blockStart
					trailerStart = blockStart
				}
			}
		}
	}

	dirRel := int64(directoryOffset) - tailStart
	if dirRel < 0 || dirRel+int64(directorySize) > int64(len(tail)) {
		return remoteZipMetadata{}, E.New("the archive has a truncated central directory")
	}
	directory := tail[dirRel : dirRel+int64(directorySize)]

	entries := make([]remoteZipEntry, 0, count)
	pos := 0
	for range count {
		if pos+46 > len(directory) || binary.LittleEndian.Uint32(directory[pos:pos+4]) != 0x02014b50 {
			return remoteZipMetadata{}, E.New("the archive has a malformed central directory")
		}
		nameLen := int(binary.LittleEndian.Uint16(directory[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(directory[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(directory[pos+32 : pos+34]))
		if pos+46+nameLen+extraLen+commentLen > len(directory) {
			return remoteZipMetadata{}, E.New("the archive has a malformed central directory")
		}
		entries = append(entries, remoteZipEntry{
			name:           string(directory[pos+46 : pos+46+nameLen]),
			versionNeeded:  binary.LittleEndian.Uint16(directory[pos+6 : pos+8]),
			flags:          binary.LittleEndian.Uint16(directory[pos+8 : pos+10]),
			method:         binary.LittleEndian.Uint16(directory[pos+10 : pos+12]),
			modifiedTime:   binary.LittleEndian.Uint16(directory[pos+12 : pos+14]),
			modifiedDate:   binary.LittleEndian.Uint16(directory[pos+14 : pos+16]),
			crc:            binary.LittleEndian.Uint32(directory[pos+16 : pos+20]),
			compressedSize: binary.LittleEndian.Uint32(directory[pos+20 : pos+24]),
			size:           binary.LittleEndian.Uint32(directory[pos+24 : pos+28]),
			externalAttrs:  binary.LittleEndian.Uint32(directory[pos+38 : pos+42]),
			offset:         binary.LittleEndian.Uint32(directory[pos+42 : pos+46]),
			end:            uint32(entriesEnd),
		})
		pos += 46 + nameLen + extraLen + commentLen
	}
	slices.SortFunc(entries, func(a remoteZipEntry, b remoteZipEntry) int {
		if a.offset < b.offset {
			return -1
		}
		if a.offset > b.offset {
			return 1
		}
		return 0
	})
	for i := 0; i < len(entries)-1; i++ {
		entries[i].end = entries[i+1].offset
	}
	return remoteZipMetadata{
		entries:         entries,
		entriesEnd:      entriesEnd,
		directoryOffset: directoryOffset,
		eocdOffset:      eocdOffset,
		trailer:         slices.Clone(tail[trailerStart-tailStart:]),
		signed:          signed,
	}, nil
}

func extractRawCompressedPayload(entry remoteZipEntry, data []byte) ([]byte, error) {
	if len(data) < 30 || binary.LittleEndian.Uint32(data[0:4]) != 0x04034b50 {
		return nil, E.New(entry.name, " has a malformed local header")
	}
	start := 30 + int(binary.LittleEndian.Uint16(data[26:28])) + int(binary.LittleEndian.Uint16(data[28:30]))
	end := start + int(entry.compressedSize)
	if end > len(data) {
		return nil, E.New(entry.name, " is corrupt")
	}
	compressed := data[start:end]
	if err := verifyCompressedPayload(entry.name, entry.method, entry.size, entry.crc, compressed); err != nil {
		return nil, err
	}
	return compressed, nil
}

func verifyCompressedPayload(name string, method uint16, size uint32, expectedCRC uint32, compressed []byte) error {
	var crc uint32
	var decodedSize uint32
	switch method {
	case zip.Store:
		decodedSize = uint32(len(compressed))
		crc = crc32.ChecksumIEEE(compressed)
	case zip.Deflate:
		reader := flate.NewReader(bytes.NewReader(compressed))
		hasher := crc32.NewIEEE()
		n, err := io.Copy(hasher, reader)
		_ = reader.Close()
		if err != nil {
			return E.Cause(err, name)
		}
		decodedSize = uint32(n)
		crc = hasher.Sum32()
	default:
		return E.New(name, " uses unsupported compression method ", method)
	}
	if decodedSize != size || crc != expectedCRC {
		return E.New(name, " is corrupt")
	}
	return nil
}

func indexDonorZips(paths []string) map[donorKey]donorZipEntry {
	index := make(map[donorKey]donorZipEntry)
	for _, path := range paths {
		reader, err := zip.OpenReader(path)
		if err != nil {
			continue
		}
		for _, f := range reader.File {
			if f.FileInfo().IsDir() || (f.Method != zip.Store && f.Method != zip.Deflate) {
				continue
			}
			if f.UncompressedSize64 > 0xffffffff || f.CompressedSize64 > 0xffffffff {
				continue
			}
			key := donorKey{crc: f.CRC32, size: uint32(f.UncompressedSize64)}
			if _, exists := index[key]; exists {
				continue
			}
			raw, rErr := f.OpenRaw()
			if rErr != nil {
				continue
			}
			compressed, cErr := io.ReadAll(raw)
			if cErr != nil || uint32(len(compressed)) != uint32(f.CompressedSize64) {
				continue
			}
			index[key] = donorZipEntry{
				method:         f.Method,
				crc:            f.CRC32,
				compressedSize: uint32(f.CompressedSize64),
				size:           uint32(f.UncompressedSize64),
				compressed:     compressed,
			}
		}
		_ = reader.Close()
	}
	return index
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

func coalesceEntryRanges(missing []remoteZipEntry) [][]remoteZipEntry {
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
	return ranges
}

func encodeLocalFileHeader(entry remoteZipEntry, extraLen int) []byte {
	header := make([]byte, 30+len(entry.name)+extraLen)
	binary.LittleEndian.PutUint32(header[0:4], 0x04034b50)
	binary.LittleEndian.PutUint16(header[4:6], entry.versionNeeded)
	binary.LittleEndian.PutUint16(header[6:8], entry.flags)
	binary.LittleEndian.PutUint16(header[8:10], entry.method)
	binary.LittleEndian.PutUint16(header[10:12], entry.modifiedTime)
	binary.LittleEndian.PutUint16(header[12:14], entry.modifiedDate)
	binary.LittleEndian.PutUint32(header[14:18], entry.crc)
	binary.LittleEndian.PutUint32(header[18:22], entry.compressedSize)
	binary.LittleEndian.PutUint32(header[22:26], entry.size)
	binary.LittleEndian.PutUint16(header[26:28], uint16(len(entry.name)))
	binary.LittleEndian.PutUint16(header[28:30], uint16(extraLen))
	copy(header[30:], entry.name)
	return header
}

func downloadRemoteZip(z remoteZipReader, dstFile string, donorZips []string, localCandidates func(string) []string, progress func(int64, int64)) error {
	meta, err := readRemoteZipMetadata(z)
	if err != nil {
		return err
	}
	donors := indexDonorZips(donorZips)
	if meta.signed {
		return downloadSignedRemoteZip(z, meta, dstFile, donors, progress)
	}
	return downloadUnsignedRemoteZip(z, meta, dstFile, donors, localCandidates, progress)
}

func downloadSignedRemoteZip(z remoteZipReader, meta remoteZipMetadata, dstFile string, donors map[donorKey]donorZipEntry, progress func(int64, int64)) error {
	out, err := os.OpenFile(dstFile, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	if err = out.Truncate(z.size); err != nil {
		return err
	}
	if _, err = out.WriteAt(meta.trailer, meta.entriesEnd); err != nil {
		return err
	}

	var reused []remoteZipEntry
	var missing []remoteZipEntry
	for _, entry := range meta.entries {
		extraLen := int(entry.end) - int(entry.offset) - 30 - len(entry.name) - int(entry.compressedSize)
		donor, ok := donors[donorKey{crc: entry.crc, size: entry.size}]
		if ok && entry.flags&0x08 == 0 && extraLen >= 0 && extraLen <= maxLocalHeaderPad &&
			donor.method == entry.method && donor.compressedSize == entry.compressedSize &&
			verifyCompressedPayload(entry.name, donor.method, donor.size, donor.crc, donor.compressed) == nil {
			header := encodeLocalFileHeader(entry, extraLen)
			if _, wErr := out.WriteAt(header, int64(entry.offset)); wErr != nil {
				return wErr
			}
			if _, wErr := out.WriteAt(donor.compressed, int64(entry.offset)+int64(len(header))); wErr != nil {
				return wErr
			}
			reused = append(reused, entry)
			continue
		}
		missing = append(missing, entry)
	}

	fetchIntoFile := func(entries []remoteZipEntry) error {
		ranges := coalesceEntryRanges(entries)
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
			if _, wErr := out.WriteAt(data, start); wErr != nil {
				return wErr
			}
		}
		return nil
	}

	if len(meta.entries) > 0 && meta.entries[0].offset > 0 {
		prefix, pErr := z.read(0, int64(meta.entries[0].offset), func(int) {})
		if pErr != nil {
			return pErr
		}
		if _, wErr := out.WriteAt(prefix, 0); wErr != nil {
			return wErr
		}
	}

	if err = fetchIntoFile(missing); err != nil {
		return err
	}
	valid, err := verifyAPKSignature(out, meta)
	if err != nil {
		return err
	}
	if !valid {
		if len(reused) == 0 {
			return E.New("the downloaded APK failed signature verification")
		}
		if err = fetchIntoFile(reused); err != nil {
			return err
		}
		valid, err = verifyAPKSignature(out, meta)
		if err != nil {
			return err
		}
		if !valid {
			return E.New("the downloaded APK failed signature verification")
		}
	}
	return out.Close()
}

func verifyAPKSignature(file *os.File, meta remoteZipMetadata) (bool, error) {
	dirRel := int64(meta.directoryOffset) - meta.entriesEnd
	if dirRel < 32 {
		return false, E.New("malformed APK signing block")
	}
	pairs := meta.trailer[8 : dirRel-24]
	var alg uint32
	var expected []byte
	for pos := 0; pos+12 <= len(pairs); {
		pairLen := binary.LittleEndian.Uint64(pairs[pos : pos+8])
		if pairLen < 4 || uint64(pos)+8+pairLen > uint64(len(pairs)) {
			return false, E.New("malformed APK signing block")
		}
		pairID := binary.LittleEndian.Uint32(pairs[pos+8 : pos+12])
		val := pairs[pos+12 : pos+8+int(pairLen)]
		pos += 8 + int(pairLen)
		if pairID != apkSigSchemeV2ID && pairID != apkSigSchemeV3ID {
			continue
		}
		parsedAlg, parsedDigest, ok := firstAPKSignerDigest(val)
		if ok {
			alg = parsedAlg
			expected = parsedDigest
			if pairID == apkSigSchemeV3ID {
				break
			}
		}
	}
	if len(expected) == 0 {
		return false, E.New("APK signing block has no supported digest")
	}
	var newHash func() hash.Hash
	switch alg {
	case 0x0101, 0x0103, 0x0201, 0x0301:
		newHash = sha256.New
	case 0x0102, 0x0104, 0x0202:
		newHash = sha512.New
	default:
		return false, E.New("unsupported APK digest algorithm ", alg)
	}

	var chunkDigests [][]byte
	buf := make([]byte, apkSigChunkSize)
	hashSectionReader := func(r io.ReaderAt, length int64) error {
		for off := int64(0); off < length; off += apkSigChunkSize {
			n := int(min(int64(apkSigChunkSize), length-off))
			if _, err := r.ReadAt(buf[:n], off); err != nil {
				return err
			}
			h := newHash()
			var prefix [5]byte
			prefix[0] = 0xa5
			binary.LittleEndian.PutUint32(prefix[1:5], uint32(n))
			h.Write(prefix[:])
			h.Write(buf[:n])
			chunkDigests = append(chunkDigests, h.Sum(nil))
		}
		return nil
	}

	if err := hashSectionReader(file, meta.entriesEnd); err != nil {
		return false, err
	}
	eocdRel := meta.eocdOffset - meta.entriesEnd
	cdBytes := meta.trailer[dirRel:eocdRel]
	if err := hashSectionReader(bytes.NewReader(cdBytes), int64(len(cdBytes))); err != nil {
		return false, err
	}
	eocdBytes := slices.Clone(meta.trailer[eocdRel:])
	binary.LittleEndian.PutUint32(eocdBytes[16:20], uint32(meta.entriesEnd))
	if err := hashSectionReader(bytes.NewReader(eocdBytes), int64(len(eocdBytes))); err != nil {
		return false, err
	}

	top := newHash()
	var topPrefix [5]byte
	topPrefix[0] = 0x5a
	binary.LittleEndian.PutUint32(topPrefix[1:5], uint32(len(chunkDigests)))
	top.Write(topPrefix[:])
	for _, d := range chunkDigests {
		top.Write(d)
	}
	return bytes.Equal(top.Sum(nil), expected), nil
}

func firstAPKSignerDigest(block []byte) (uint32, []byte, bool) {
	readSlice := func(b []byte) ([]byte, []byte, bool) {
		if len(b) < 4 {
			return nil, nil, false
		}
		n := int(binary.LittleEndian.Uint32(b[:4]))
		if n < 0 || 4+n > len(b) {
			return nil, nil, false
		}
		return b[4 : 4+n], b[4+n:], true
	}
	signers, _, ok := readSlice(block)
	if !ok {
		return 0, nil, false
	}
	signer, _, ok := readSlice(signers)
	if !ok {
		return 0, nil, false
	}
	signedData, _, ok := readSlice(signer)
	if !ok {
		return 0, nil, false
	}
	digests, _, ok := readSlice(signedData)
	if !ok {
		return 0, nil, false
	}
	for len(digests) > 0 {
		var entry []byte
		entry, digests, ok = readSlice(digests)
		if !ok || len(entry) < 8 {
			return 0, nil, false
		}
		alg := binary.LittleEndian.Uint32(entry[:4])
		digest, _, dOk := readSlice(entry[4:])
		if !dOk {
			return 0, nil, false
		}
		switch alg {
		case 0x0101, 0x0102, 0x0103, 0x0104, 0x0201, 0x0202, 0x0301:
			return alg, digest, true
		}
	}
	return 0, nil, false
}

func downloadUnsignedRemoteZip(z remoteZipReader, meta remoteZipMetadata, dstFile string, donors map[donorKey]donorZipEntry, localCandidates func(string) []string, progress func(int64, int64)) error {
	type resolvedItem struct {
		method     uint16
		compressed []byte
	}
	resolved := make([]resolvedItem, len(meta.entries))
	missingIdx := make(map[uint32]int)
	var missing []remoteZipEntry

	for i, entry := range meta.entries {
		if strings.HasSuffix(entry.name, "/") {
			continue
		}
		if donor, ok := donors[donorKey{crc: entry.crc, size: entry.size}]; ok &&
			verifyCompressedPayload(entry.name, donor.method, donor.size, donor.crc, donor.compressed) == nil {
			resolved[i] = resolvedItem{method: donor.method, compressed: donor.compressed}
			continue
		}
		if localCandidates != nil && entry.mode()&os.ModeSymlink == 0 {
			reused := false
			for _, candidate := range localCandidates(entry.name) {
				if existing, ok := matchesZipEntry(candidate, entry); ok {
					resolved[i] = resolvedItem{method: zip.Store, compressed: existing}
					reused = true
					break
				}
			}
			if reused {
				continue
			}
		}
		missingIdx[entry.offset] = i
		missing = append(missing, entry)
	}

	ranges := coalesceEntryRanges(missing)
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
			compressed, decErr := extractRawCompressedPayload(entry, data[relStart:relEnd])
			if decErr != nil {
				return decErr
			}
			resolved[missingIdx[entry.offset]] = resolvedItem{method: entry.method, compressed: compressed}
		}
	}

	out, err := os.Create(dstFile)
	if err != nil {
		return err
	}
	defer out.Close()
	writer := zip.NewWriter(out)
	for i, entry := range meta.entries {
		header := &zip.FileHeader{
			Name:               entry.name,
			CreatorVersion:     (3 << 8) | 20,
			ReaderVersion:      20,
			ExternalAttrs:      entry.externalAttrs,
			CRC32:              entry.crc,
			UncompressedSize64: uint64(entry.size),
		}
		if strings.HasSuffix(entry.name, "/") {
			header.Method = zip.Store
			if _, cErr := writer.CreateRaw(header); cErr != nil {
				return cErr
			}
			continue
		}
		header.Method = resolved[i].method
		header.CompressedSize64 = uint64(len(resolved[i].compressed))
		w, cErr := writer.CreateRaw(header)
		if cErr != nil {
			return cErr
		}
		if _, wErr := w.Write(resolved[i].compressed); wErr != nil {
			return wErr
		}
	}
	if err = writer.Close(); err != nil {
		return err
	}
	return out.Close()
}

func extractZipArchive(archivePath string, directory string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer reader.Close()
	cleanBase := filepath.Clean(directory) + string(os.PathSeparator)
	for _, entry := range reader.File {
		target := filepath.Join(directory, filepath.FromSlash(entry.Name))
		if target != filepath.Clean(directory) && !strings.HasPrefix(target, cleanBase) {
			return E.New("unsafe archive entry ", entry.Name)
		}
		if strings.HasSuffix(entry.Name, "/") || entry.FileInfo().IsDir() {
			if err = os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, oErr := entry.Open()
		if oErr != nil {
			return oErr
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			link, rErr := io.ReadAll(rc)
			_ = rc.Close()
			if rErr != nil {
				return rErr
			}
			_ = os.Remove(target)
			if err = os.Symlink(string(link), target); err != nil {
				return err
			}
			continue
		}
		perm := entry.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		out, cErr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if cErr != nil {
			_ = rc.Close()
			return cErr
		}
		_, cpErr := io.Copy(out, rc)
		closeErr := out.Close()
		_ = rc.Close()
		if cpErr != nil {
			return cpErr
		}
		if closeErr != nil {
			return closeErr
		}
		if entry.Mode().Perm() != 0 {
			_ = os.Chmod(target, entry.Mode().Perm())
		}
	}
	return nil
}
