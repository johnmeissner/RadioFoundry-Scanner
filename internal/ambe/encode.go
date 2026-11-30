package ambe

// EncodeDMR builds a 72-bit on-air DMR AMBE frame (one bit per byte) from 49 parameter bits: the Golay
// codes, the scrambling of C1 and the DMR interleave. It's the inverse of the decoder's frame handling, used by
// the tests and the radio simulator to make valid voice frames; it is not a speech encoder.
func EncodeDMR(ad [49]byte) []byte {
	var fr [4][24]byte
	// C0: 12 data bits d[0..11] -> Golay(23,12) in fr[0][1..23], data MSB at fr[0][23]
	c0 := 0
	for i := 0; i < 12; i++ {
		c0 = c0<<1 | int(ad[i]&1)
	}
	b0 := golayEncode(c0)
	for i := 0; i < 23; i++ {
		fr[0][i+1] = byte(b0 >> i & 1)
	}
	// fr[0][0]: the Golay(24,12) overall parity
	p := 0
	for i := 0; i < 23; i++ {
		p ^= int(fr[0][i+1])
	}
	fr[0][0] = byte(p)
	// C1: d[12..23] -> Golay(23,12) in fr[1][0..22], then scrambled with the sequence seeded by C0
	c1 := 0
	for i := 12; i < 24; i++ {
		c1 = c1<<1 | int(ad[i]&1)
	}
	b1 := golayEncode(c1)
	for i := 0; i < 23; i++ {
		fr[1][i] = byte(b1 >> i & 1)
	}
	demodulate(&fr) // XOR with the same sequence: scrambling and descrambling are one operation
	// C2: d[24..34] -> fr[2][10..0]; C3: d[35..48] -> fr[3][13..0]
	for j, k := 10, 24; j >= 0; j, k = j-1, k+1 {
		fr[2][j] = ad[k] & 1
	}
	for j, k := 13, 35; j >= 0; j, k = j-1, k+1 {
		fr[3][j] = ad[k] & 1
	}
	bits := make([]byte, 72)
	for i := 0; i < 36; i++ {
		bits[2*i] = fr[rW[i]][rX[i]]
		bits[2*i+1] = fr[rY[i]][rZ[i]]
	}
	return bits
}

// golayEncode returns the 23-bit Golay codeword: data in bits 22..11, parity in 10..0.
func golayEncode(data int) int {
	parity := 0
	for i := 0; i < 12; i++ {
		if data&(0x800>>i) != 0 {
			parity ^= golayGenerator[i]
		}
	}
	return data<<11 | parity
}

// paramBits lists the positions of b0..b8 in the 49 parameter bits, most significant first.
var paramBits = [9][]int{
	{0, 1, 2, 3, 37, 38, 39},
	{4, 5, 6, 7, 35},
	{8, 9, 10, 11, 36},
	{12, 13, 14, 15, 16, 17, 18, 19, 40},
	{20, 21, 22, 23, 41, 42, 43},
	{24, 25, 26, 27, 44},
	{28, 29, 30, 45},
	{31, 32, 33, 46},
	{34, 47, 48},
}

// Params packs the quantizer indexes b0 (pitch) .. b8 into 49 parameter bits; for tests and the simulator.
func Params(b [9]int) [49]byte {
	var ad [49]byte
	for i, pos := range paramBits {
		for k, p := range pos {
			ad[p] = byte(b[i] >> (len(pos) - 1 - k) & 1)
		}
	}
	return ad
}

// PitchHz is the fundamental frequency that pitch index b0 decodes to.
func PitchHz(b0 int) float64 { return float64(ambeW0table[b0]) * 8000 }
