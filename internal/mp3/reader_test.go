package mp3

import (
	"bytes"
	"io"
	"testing"
)

func testFrame(padded bool, crc bool, back int) []byte {
	return testBitrateFrame(128, padded, crc, back)
}
func testBitrateFrame(kbps int, padded bool, crc bool, back int) []byte {
	n := 144 * kbps * 1000 / 44100
	if padded {
		n++
	}
	b := make([]byte, n)
	copy(b, []byte{0xff, 0xfb, 0x90, 0})
	if kbps == 192 {
		b[2] = 0xb0
	}
	if padded {
		b[2] |= 2
	}
	offset := 4
	if crc {
		b[1] &= 0xfe
		offset = 6
	}
	b[offset] = byte(back >> 1)
	b[offset+1] = byte(back&1) << 7
	return b
}

func Test192FramesAndCBR(t *testing.T) {
	for _, crc := range []bool{false, true} {
		first := testBitrateFrame(192, false, crc, 0)
		second := testBitrateFrame(192, true, crc, 511)
		if len(first) != 626 || len(second) != 627 {
			t.Fatal("incorrect 192 kbps frame length")
		}
		audio := append(first, second...)
		if n, err := parseAll(audio); err != nil || n != 2 {
			t.Fatalf("192 kbps CRC=%v: %d %v", crc, n, err)
		}
		tagged := append([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, 0}, audio...)
		tag := make([]byte, 128)
		copy(tag, "TAG")
		tagged = append(tagged, tag...)
		if n, err := parseAll(tagged); err != nil || n != 2 {
			t.Fatalf("tagged 192 kbps: %d %v", n, err)
		}
		if _, err := parseAll(audio[:len(audio)-1]); err == nil {
			t.Fatal("accepted truncated 192 kbps frame")
		}
	}
	for _, rates := range [][2]int{{128, 192}, {192, 128}} {
		audio := append(testBitrateFrame(rates[0], false, false, 0), testBitrateFrame(rates[1], false, false, 0)...)
		if n, err := parseAll(audio); n != 1 || err == nil {
			t.Fatalf("accepted VBR %v: %d %v", rates, n, err)
		}
	}
}
func parseAll(b []byte) (int, error) {
	r, err := New(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return 0, err
	}
	n := 0
	for {
		_, err = r.Next()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
	}
}
func TestFramesAndTags(t *testing.T) {
	audio := append(testFrame(false, false, 0), testFrame(true, true, 381)...)
	for _, version := range []byte{2, 3, 4} {
		h := []byte{'I', 'D', '3', version, 0, 0, 0, 0, 0, 3}
		b := append(h, 1, 2, 3)
		b = append(b, audio...)
		tag := make([]byte, 128)
		copy(tag, "TAG")
		b = append(b, tag...)
		if n, err := parseAll(b); err != nil || n != 2 {
			t.Fatalf("version %d: n=%d err=%v", version, n, err)
		}
	}
	h := []byte{'I', 'D', '3', 4, 0, 0x10, 0, 0, 0, 1}
	b := append(append([]byte{}, h...), 0)
	footer := append([]byte("3DI"), h[3:]...)
	b = append(b, footer...)
	b = append(b, audio...)
	if n, err := parseAll(b); err != nil || n != 2 {
		t.Fatalf("footer: %d %v", n, err)
	}
	if n, err := parseAll(audio); err != nil || n != 2 {
		t.Fatalf("untagged: %d %v", n, err)
	}
}
func TestRejectMalformed(t *testing.T) {
	frame := testFrame(false, false, 0)
	cases := map[string][]byte{
		"empty": {}, "short": {0xff, 0xfb}, "truncated frame": frame[:416],
		"truncated ID3": []byte("ID3"), "oversize tag": append([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 4, 0}, frame...),
		"bad syncsafe":        append([]byte{'I', 'D', '3', 4, 0, 0, 0x80, 0, 0, 0}, frame...),
		"bad footer":          append([]byte{'I', 'D', '3', 4, 0, 0x10, 0, 0, 0, 0}, frame...),
		"bad flags":           append([]byte{'I', 'D', '3', 3, 0, 0x10, 0, 0, 0, 0}, frame...),
		"reservoir underflow": testFrame(false, false, 1), "truncated ID3v1": append(append([]byte{}, frame...), []byte("TAG")...),
		"garbage before audio": append([]byte{0}, frame...),
	}
	for name, mutate := range map[string]func([]byte){
		"mpeg2": func(b []byte) { b[1] &= 0xf7 }, "layer2": func(b []byte) { b[1] |= 4 },
		"wrong bitrate": func(b []byte) { b[2] = 0xa0 }, "wrong sample rate": func(b []byte) { b[2] |= 4 },
		"mono": func(b []byte) { b[3] |= 0xc0 }, "reserved emphasis": func(b []byte) { b[3] |= 2 },
		"bad sync":            func(b []byte) { b[0] = 0xfe },
		"bad side big_values": func(b []byte) { b[8] = 0xff; b[9] = 0x80 },
	} {
		b := append([]byte{}, frame...)
		mutate(b)
		cases[name] = b
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseAll(b); err == nil {
				t.Fatal("accepted malformed audio")
			}
		})
	}
}
func TestNoResynchronization(t *testing.T) {
	b := append(testFrame(false, false, 0), bytes.Repeat([]byte{0xff}, 8192)...)
	b = append(b, testFrame(false, false, 0)...)
	n, err := parseAll(b)
	if n != 1 || err == nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
func FuzzReader(f *testing.F) {
	f.Add(testFrame(false, false, 0))
	f.Add(testBitrateFrame(192, true, true, 0))
	f.Add([]byte("ID3\x04\x00\x00\x7f\x7f\x7f\x7f"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := New(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		for i := 0; i <= len(b)/417; i++ {
			frame, err := r.Next()
			if err != nil {
				return
			}
			if len(frame) != 417 && len(frame) != 418 && len(frame) != 626 && len(frame) != 627 {
				t.Fatal("invalid size")
			}
		}
		t.Fatal("parser did not consume input within bounded iterations")
	})
}
