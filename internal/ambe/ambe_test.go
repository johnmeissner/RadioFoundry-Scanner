package ambe

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"testing"
)

// testFrames makes a varied stream: runs of slowly changing speech-like parameters with valid FEC, the same with
// bit errors, silence frames, erasures and noise.
func testFrames(count int) []byte {
	r := rand.New(rand.NewSource(7))
	var out []byte
	var ad [49]byte
	setField := func(val int, idx ...int) {
		for k, i := range idx {
			ad[i] = byte(val >> (len(idx) - 1 - k) & 1)
		}
	}
	b0 := 40
	for f := 0; f < count; f++ {
		for i := range ad {
			ad[i] = byte(r.Intn(2))
		}
		b0 += r.Intn(7) - 3
		if b0 < 0 {
			b0 = 0
		}
		if b0 > 119 {
			b0 = 119
		}
		setField(b0, 0, 1, 2, 3, 37, 38, 39)
		switch {
		case f%37 == 5:
			setField(124, 0, 1, 2, 3, 37, 38, 39) // silence
		case f%53 == 9:
			setField(121, 0, 1, 2, 3, 37, 38, 39) // erasure
		}
		bits := EncodeDMR(ad)
		switch {
		case f%11 == 3: // a few correctable errors
			bits[r.Intn(72)] ^= 1
			bits[r.Intn(72)] ^= 1
		case f%29 == 7: // heavy errors: the repeat path
			for k := 0; k < 12; k++ {
				bits[r.Intn(72)] ^= 1
			}
		case f%61 == 13: // noise
			for k := range bits {
				bits[k] = byte(r.Intn(2))
			}
		}
		out = append(out, bits...)
	}
	return out
}

func decodeAll(frames []byte) []int16 {
	d := New()
	var pcm []int16
	buf := make([]int16, 160)
	for i := 0; i+72 <= len(frames); i += 72 {
		d.DecodeDMR(frames[i:i+72], buf)
		pcm = append(pcm, buf...)
	}
	return pcm
}

// snr compares two signals: 10 log10(signal power / error power).
func snr(ref, got []int16) float64 {
	var s, e float64
	for i := range ref {
		s += float64(ref[i]) * float64(ref[i])
		d := float64(ref[i]) - float64(got[i])
		e += d * d
	}
	if e == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(s/e)
}

func TestEncodeDecodeParams(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 500; n++ {
		var ad [49]byte
		for i := range ad {
			ad[i] = byte(r.Intn(2))
		}
		bits := EncodeDMR(ad)
		// up to 3 errors in C0's 23 bits are corrected
		fr := Deinterleave(bits)
		for k := 0; k < 3; k++ {
			fr[0][1+r.Intn(23)] ^= 1
		}
		var got [49]byte
		eccC0(&fr)
		demodulate(&fr)
		eccData(&fr, &got)
		if got != ad {
			t.Fatalf("frame %d: parameters didn't survive encode/decode", n)
		}
	}
}

// TestGolden compares with mbelib's own output for the same frames (testdata, made by the C reference).
func TestGolden(t *testing.T) {
	frames, err := os.ReadFile("testdata/frames.bin")
	if err != nil {
		t.Skip("no golden data")
	}
	raw, err := os.ReadFile("testdata/mbelib_pcm.bin")
	if err != nil {
		t.Fatal(err)
	}
	ref := make([]int16, len(raw)/2)
	_ = binary.Read(bytes.NewReader(raw), binary.LittleEndian, ref)
	got := decodeAll(frames)
	if len(got) != len(ref) {
		t.Fatalf("%d samples, mbelib %d", len(got), len(ref))
	}
	if s := snr(ref, got); s < 40 {
		t.Fatalf("SNR against mbelib %.1f dB, want >= 40", s)
	} else {
		t.Logf("SNR against mbelib: %.1f dB over %d frames", s, len(frames)/72)
	}
}

// TestAgainstC runs the C reference (testdata/mbelib_harness.c built against mbelib) when MBELIB_HARNESS points
// at it; see THIRD_PARTY.md.
func TestAgainstC(t *testing.T) {
	h := os.Getenv("MBELIB_HARNESS")
	if h == "" {
		t.Skip("MBELIB_HARNESS not set")
	}
	frames := testFrames(3000)
	cmd := exec.Command(h)
	cmd.Stdin = bytes.NewReader(frames)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := make([]int16, len(raw)/2)
	_ = binary.Read(bytes.NewReader(raw), binary.LittleEndian, ref)
	got := decodeAll(frames)
	worst, worstAt := 1e9, 0
	for f := 0; f < len(ref)/160; f++ {
		s := snr(ref[f*160:(f+1)*160], got[f*160:(f+1)*160])
		if s < worst {
			worst, worstAt = s, f
		}
	}
	t.Logf("overall SNR %.1f dB; worst frame %d: %.1f dB", snr(ref, got), worstAt, worst)
	if s := snr(ref, got); s < 40 {
		t.Fatalf("SNR %.1f dB", s)
	}
	if os.Getenv("WRITE_GOLDEN") != "" {
		_ = os.MkdirAll("testdata", 0o755)
		_ = os.WriteFile("testdata/frames.bin", frames[:300*72], 0o644)
		_ = os.WriteFile("testdata/mbelib_pcm.bin", raw[:300*320], 0o644)
	}
}
