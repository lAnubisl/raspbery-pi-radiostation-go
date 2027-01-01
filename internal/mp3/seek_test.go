package mp3

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestIndexedDurationAndSeekWithTagsPaddingAndReservoir(t *testing.T) {
	for _, bitrate := range []int{128, 192} {
		t.Run(fmt.Sprintf("%dkbps", bitrate), func(t *testing.T) {
			testIndexedDurationAndSeek(t, bitrate)
		})
	}
}

func testIndexedDurationAndSeek(t *testing.T, bitrate int) {
	frames, data := taggedTestFrames(bitrate)
	path := filepath.Join(t.TempDir(), "tagged.mp3")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := InspectContext(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Frames != 1024 || len(info.points) != 4 || math.Abs(info.DurationSeconds()-float64(1024*Samples)/SampleRate) > 1e-9 {
		t.Fatal("duration/index", info)
	}
	f, reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	testSeekTargets(t, reader, info, frames)
	testSeekErrors(t, reader, info)
}

func taggedTestFrames(bitrate int) ([][]byte, []byte) {
	var frames [][]byte
	data := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 3, 1, 2, 3}
	for i := 0; i < 1024; i++ {
		back := 0
		if i == 1 {
			back = 300
		}
		if i > 1 {
			back = 511
		}
		frame := testBitrateFrame(bitrate, i%3 != 0, i%2 == 0, back)
		frame[len(frame)-1] = byte(i)
		frames = append(frames, frame)
		data = append(data, frame...)
	}
	tag := make([]byte, 128)
	copy(tag, "TAG")
	return frames, append(data, tag...)
}

func testSeekTargets(t *testing.T, reader *Reader, info *Info, frames [][]byte) {
	for _, target := range []int64{777, 0, 256, 1, 1023, 21, 1024} {
		history, err := reader.SeekFrame(context.Background(), info, target, 20)
		if err != nil {
			t.Fatalf("seek %d: %v", target, err)
		}
		start := target - 20
		if start < 0 {
			start = 0
		}
		if len(history) != int(target-start) {
			t.Fatal("bad pre-roll count")
		}
		for i, frame := range history {
			if !bytes.Equal(frame, frames[int(start)+i]) {
				t.Fatal("wrong pre-roll")
			}
		}
		frame, err := reader.Next()
		if target == 1024 {
			if err != io.EOF {
				t.Fatal("duration endpoint is not EOF", err)
			}
		} else if err != nil || !bytes.Equal(frame, frames[target]) {
			t.Fatalf("wrong target frame %d: %v", target, err)
		}
	}
}

func testSeekErrors(t *testing.T, reader *Reader, info *Info) {
	if _, err := reader.SeekFrame(context.Background(), info, 1024, 0); err != nil {
		t.Fatal("EOF checkpoint", err)
	}
	if _, err := reader.SeekFrame(context.Background(), info, -1, 20); err == nil {
		t.Fatal("negative seek accepted")
	}
	if _, err := reader.SeekFrame(context.Background(), info, 1025, 20); err == nil {
		t.Fatal("out of range seek accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.SeekFrame(ctx, info, 500, 20); err != context.Canceled {
		t.Fatal("seek ignored cancellation", err)
	}
}
