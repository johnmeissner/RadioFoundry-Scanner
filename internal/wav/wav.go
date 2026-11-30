// Package wav writes 16-bit PCM mono WAV files.
package wav

import (
	"bytes"
	"encoding/binary"
)

// Encode returns a WAV file of 16-bit mono samples at rate Hz.
func Encode(pcm []int16, rate int) []byte {
	var b bytes.Buffer
	data := uint32(len(pcm) * 2)
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+data)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&b, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*2))
	binary.Write(&b, binary.LittleEndian, uint16(2))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, data)
	binary.Write(&b, binary.LittleEndian, pcm)
	return b.Bytes()
}

// Gain scales samples so the peak reaches target (0 < target <= 32767), at most maxGain times.
// Returns a new slice; quiet radio audio otherwise plays back very low.
func Gain(pcm []int16, target int, maxGain float64) []int16 {
	peak := 0
	for _, s := range pcm {
		v := int(s)
		if v < 0 {
			v = -v
		}
		if v > peak {
			peak = v
		}
	}
	out := make([]int16, len(pcm))
	if peak == 0 {
		copy(out, pcm)
		return out
	}
	g := float64(target) / float64(peak)
	if g > maxGain {
		g = maxGain
	}
	if g < 1 {
		g = 1
	}
	for i, s := range pcm {
		v := float64(s) * g
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}
