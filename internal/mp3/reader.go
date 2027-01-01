// Package mp3 reads a deliberately narrow broadcast format without decoding.
package mp3

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

const Samples = 1152
const SampleRate = 44100
const MaxFrameSize = 627

type Reader struct {
	r                  io.ReadSeeker
	start, end, offset int64
	remaining          int64
	reservoir          int
	bitrate            int
}

// New checks tag boundaries using seeks, never allocating a tag-sized buffer.
// Corruption is fail-closed: zero resynchronization attempts, no damaged bytes
// or false-positive sync words can enter the broadcast.
func New(r io.ReadSeeker, size int64) (*Reader, error) {
	if size < 4 {
		return nil, fmt.Errorf("file too short")
	}
	end, err := findTaggedEnd(r, size)
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var header [10]byte
	n, err := io.ReadFull(r, header[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	start := int64(0)
	if n >= 3 && string(header[:3]) == "ID3" {
		start, err = parseID3v2(r, header[:], n, end)
		if err != nil {
			return nil, err
		}
	}
	if end-start < 4 {
		return nil, fmt.Errorf("no audio after tags")
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	return &Reader{r: r, remaining: end - start, start: start, end: end, offset: start}, nil
}

func findTaggedEnd(r io.ReadSeeker, size int64) (int64, error) {
	if size < 128 {
		return size, nil
	}
	if _, err := r.Seek(size-128, io.SeekStart); err != nil {
		return 0, err
	}
	var tag [3]byte
	if _, err := io.ReadFull(r, tag[:]); err != nil {
		return 0, err
	}
	if string(tag[:]) == "TAG" {
		return size - 128, nil
	}
	return size, nil
}

func parseID3v2(r io.ReadSeeker, header []byte, n int, end int64) (int64, error) {
	if n != 10 {
		return 0, fmt.Errorf("truncated ID3v2 header")
	}
	v := header[3]
	if v < 2 || v > 4 || header[4] == 255 {
		return 0, fmt.Errorf("unsupported ID3v2 version")
	}
	mask, err := id3FlagMask(v)
	if err != nil {
		return 0, err
	}
	if header[5]&mask != 0 {
		return 0, fmt.Errorf("invalid ID3v2 flags")
	}
	length, err := id3TagLength(header[6:10])
	if err != nil {
		return 0, err
	}
	start := int64(10) + length
	footer := v == 4 && header[5]&0x10 != 0
	if footer {
		start += 10
	}
	if start > end {
		return 0, fmt.Errorf("ID3v2 size exceeds file")
	}
	if footer {
		if err := validateID3Footer(r, start-10, header); err != nil {
			return 0, err
		}
	}
	return start, nil
}

func id3FlagMask(version byte) (byte, error) {
	switch version {
	case 3:
		return 0x1f, nil
	case 4:
		return 0x0f, nil
	default:
		return 0x3f, nil
	}
}

func id3TagLength(size []byte) (int64, error) {
	var length int64
	for _, b := range size {
		if b&0x80 != 0 {
			return 0, fmt.Errorf("invalid ID3v2 synchsafe size")
		}
		length = length<<7 | int64(b)
	}
	return length, nil
}

func validateID3Footer(r io.ReadSeeker, offset int64, header []byte) error {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	var footer [10]byte
	if _, err := io.ReadFull(r, footer[:]); err != nil {
		return err
	}
	if string(footer[:3]) != "3DI" || !bytes.Equal(footer[3:], header[3:]) {
		return fmt.Errorf("invalid ID3v2 footer")
	}
	return nil
}

func (r *Reader) Next() ([]byte, error) {
	if r.remaining == 0 {
		return nil, io.EOF
	}
	if r.remaining < 4 {
		return nil, fmt.Errorf("truncated MP3 header")
	}
	var h [4]byte
	if _, err := io.ReadFull(r.r, h[:]); err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	v := binary.BigEndian.Uint32(h[:])
	if v>>21 != 0x7ff {
		return nil, fmt.Errorf("invalid MP3 sync (resynchronization disabled)")
	}
	bitrate := 0
	switch (v >> 12) & 15 {
	case 9:
		bitrate = 128000
	case 11:
		bitrate = 192000
	}
	if (v>>19)&3 != 3 || (v>>17)&3 != 1 || bitrate == 0 || (v>>10)&3 != 0 || (v>>6)&3 == 3 {
		return nil, fmt.Errorf("require MPEG-1 Layer III, CBR 128 or 192 kbps, 44100 Hz, two channels")
	}
	if r.bitrate != 0 && r.bitrate != bitrate {
		return nil, fmt.Errorf("variable bitrate within a file is unsupported")
	}
	if v&3 == 2 {
		return nil, fmt.Errorf("reserved emphasis")
	}
	length := 144*bitrate/44100 + int((v>>9)&1)
	if int64(length) > r.remaining {
		return nil, fmt.Errorf("truncated MP3 frame")
	}
	frame := make([]byte, length)
	copy(frame, h[:])
	if _, err := io.ReadFull(r.r, frame[4:]); err != nil {
		return nil, fmt.Errorf("read frame: %w", err)
	}
	offset := 4
	if (v>>16)&1 == 0 {
		offset += 2
	} // optional CRC precedes side information
	back := int(frame[offset])<<1 | int(frame[offset+1]>>7)
	if back > r.reservoir {
		return nil, fmt.Errorf("bit reservoir refers before start of audio")
	}
	if err := checkSideInfo(frame[offset:offset+32], (back+length-offset-32)*8); err != nil {
		return nil, err
	}
	r.reservoir += length - offset - 32
	if r.reservoir > 511 {
		r.reservoir = 511
	}
	r.remaining -= int64(length)
	r.offset += int64(length)
	r.bitrate = bitrate
	return frame, nil
}

// MPEG-1 stereo side information occupies 256 bits. Check bounded structural
// fields without interpreting Huffman audio or allocating decoder state.
func checkSideInfo(side []byte, availableBits int) error {
	bit := 20 // main_data_begin, private bits, two channels of scfsi
	read := func(n int) int {
		v := 0
		for i := 0; i < n; i++ {
			v = v<<1 | int((side[bit/8]>>uint(7-bit%8))&1)
			bit++
		}
		return v
	}
	total := 0
	for gr := 0; gr < 4; gr++ {
		granuleTotal, err := checkSideInfoGranule(read)
		if err != nil {
			return err
		}
		total += granuleTotal
	}
	if total > availableBits {
		return fmt.Errorf("side information audio length exceeds available reservoir")
	}
	return nil
}

func checkSideInfoGranule(read func(int) int) (int, error) {
	part2_3Length := read(12)
	if read(9) > 288 {
		return 0, fmt.Errorf("invalid side information big_values")
	}
	read(8)
	read(4)
	window := read(1)
	tables := 3
	if window != 0 {
		if err := checkWindowBlock(read); err != nil {
			return 0, err
		}
		tables = 2
	}
	if err := checkHuffmanTables(read, tables); err != nil {
		return 0, err
	}
	if err := checkSideInfoRegions(read, window); err != nil {
		return 0, err
	}
	read(3)
	return part2_3Length, nil
}

func checkWindowBlock(read func(int) int) error {
	if read(2) == 0 {
		return fmt.Errorf("reserved window block type")
	}
	read(1)
	return nil
}

func checkHuffmanTables(read func(int) int, tables int) error {
	for i := 0; i < tables; i++ {
		table := read(5)
		if table == 4 || table == 14 {
			return fmt.Errorf("reserved Huffman table in side information")
		}
	}
	return nil
}

func checkSideInfoRegions(read func(int) int, window int) error {
	if window != 0 {
		read(9)
		return nil
	}
	region0 := read(4)
	region1 := read(3)
	if region0+region1 > 20 {
		return fmt.Errorf("invalid side information regions")
	}
	return nil
}

func Open(path string) (*os.File, *Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("not a regular file")
	}
	var r *Reader
	if err == nil {
		r, err = New(f, st.Size())
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, r, nil
}

func Validate(path string) error {
	return ValidateContext(context.Background(), path)
}

func ValidateContext(ctx context.Context, path string) error {
	_, err := InspectContext(ctx, path)
	return err
}

type seekPoint struct {
	frame, offset      int64
	reservoir, bitrate int
}

// Info stores a sparse index, roughly one entry per 6.7 seconds, not audio.
type Info struct {
	Frames int64
	points []seekPoint
}

func (info *Info) DurationSeconds() float64 { return float64(info.Frames) * Samples / SampleRate }

func InspectContext(ctx context.Context, path string) (*Info, error) {
	f, r, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info := &Info{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.remaining > 0 && info.Frames%256 == 0 {
			info.points = append(info.points, seekPoint{frame: info.Frames, offset: r.offset, reservoir: r.reservoir, bitrate: r.bitrate})
		}
		_, err = r.Next()
		if err == io.EOF {
			return info, nil
		}
		if err != nil {
			return nil, err
		}
		info.Frames++
	}
}

// SeekFrame restores parsing context at a checkpoint and reads at most 256 plus
// preRoll frames. The returned preceding frames prime MP3 decoders after a jump.
func (r *Reader) SeekFrame(ctx context.Context, info *Info, target int64, preRoll int) ([][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if info == nil || target < 0 || target > info.Frames || len(info.points) == 0 || preRoll < 0 {
		return nil, fmt.Errorf("invalid MP3 seek")
	}
	start := target - int64(preRoll)
	if start < 0 {
		start = 0
	}
	index := start / 256
	if index >= int64(len(info.points)) {
		index = int64(len(info.points) - 1)
	}
	point := info.points[index]
	if _, err := r.r.Seek(point.offset, io.SeekStart); err != nil {
		return nil, err
	}
	r.offset, r.remaining = point.offset, r.end-point.offset
	r.reservoir, r.bitrate = point.reservoir, point.bitrate
	var history [][]byte
	for i := point.frame; i < target; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		frame, err := r.Next()
		if err != nil {
			return nil, err
		}
		if i >= start {
			history = append(history, frame)
		}
	}
	return history, nil
}
