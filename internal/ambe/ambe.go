// Package ambe decodes DMR voice: AMBE+2 "3600x2450" frames (72 bits on air, 49 parameter bits) to 8 kHz PCM.
//
// It is a Go port of the AMBE 3600x2450 decoder of mbelib 1.3.0 (Copyright (C) 2010 mbelib Author, ISC license,
// see THIRD_PARTY.md), with the DMR frame de-interleaving schedule of DSD (ISC license). The arithmetic follows
// mbelib's single-precision float code so the output matches it closely; see ambe_test.go.
package ambe

import "math"

const (
	n      = 160 // samples per 20 ms frame
	maxL   = 56
	mPI    = math.Pi
	mE     = math.E
	mSqrt2 = math.Sqrt2
)

type params struct {
	w0     float32
	L      int
	K      int
	Vl     [57]int
	Ml     [57]float32
	log2Ml [57]float32
	PHIl   [57]float32
	PSIl   [57]float32
	gamma  float32
	repeat int
}

// Decoder holds one voice stream's state (each call or slot needs its own).
type Decoder struct {
	cur, prev, prevEnh params
	uvQuality          int
	rnd                func() uint32 // 31-bit random numbers
	seed               uint32
	// Errors from the last frame: C0 Golay corrections, all corrections.
	Errs, Errs2 int
}

// RandMax is the range of the noise source (mbelib uses the C library's rand()).
const RandMax = 0x7FFFFFFF

// New returns a decoder (unvoiced quality 3, as DSD uses).
func New() *Decoder {
	d := &Decoder{uvQuality: 3, seed: 12345}
	d.rnd = d.lcg
	d.Reset()
	return d
}

// SetRand replaces the noise source (tests use the same one as the C reference).
func (d *Decoder) SetRand(f func() uint32) { d.rnd = f }

func (d *Decoder) lcg() uint32 {
	d.seed = d.seed*1103515245 + 12345
	return (d.seed >> 1) & RandMax
}

func (d *Decoder) rand() float32 { return float32(d.rnd()) / float32(RandMax) }

func (d *Decoder) randPhase() float32 { return d.rand()*(float32(mPI)*2) - float32(mPI) }

// Reset starts a new stream.
func (d *Decoder) Reset() { initParms(&d.cur, &d.prev, &d.prevEnh) }

func cosf(x float32) float32 { return float32(math.Cos(float64(x))) }

func moveParms(cur, prev *params) {
	prev.w0, prev.L, prev.K, prev.gamma, prev.repeat = cur.w0, cur.L, cur.K, cur.gamma, cur.repeat
	prev.Ml, prev.Vl, prev.log2Ml, prev.PHIl, prev.PSIl = cur.Ml, cur.Vl, cur.log2Ml, cur.PHIl, cur.PSIl
}

func useLastParms(cur, prev *params) { moveParms(prev, cur) }

func initParms(cur, prev, prevEnh *params) {
	prev.w0 = 0.09378
	prev.L = 30
	prev.K = 10
	prev.gamma = 0
	for l := 0; l <= maxL; l++ {
		prev.Ml[l] = 0
		prev.Vl[l] = 0
		prev.log2Ml[l] = 0
		prev.PHIl[l] = 0
		prev.PSIl[l] = float32(mPI / 2)
	}
	prev.repeat = 0
	moveParms(prev, cur)
	moveParms(prev, prevEnh)
}

// --- forward error correction (mbelib ecc.c) ---

func checkGolayBlock(block int64) int64 {
	mask := int64(0x400000)
	ecc := 0
	for i := 0; i < 12; i++ {
		if block&mask != 0 {
			ecc ^= golayGenerator[i]
		}
		mask >>= 1
	}
	syndrome := ecc ^ int(block&0x7ff)
	data := int(block>>11) ^ golayMatrix[syndrome]
	return int64(data)
}

// golay2312 corrects a Golay(23,12) word: in[0..10] parity, in[11..22] data. Returns the corrections.
func golay2312(in []byte, out []byte) int {
	var block int64
	for i := 22; i >= 0; i-- {
		block = block<<1 + int64(in[i])
	}
	block = checkGolayBlock(block)
	for i := 22; i >= 11; i-- {
		out[i] = byte((block & 2048) >> 11)
		block <<= 1
	}
	for i := 10; i >= 0; i-- {
		out[i] = in[i]
	}
	errs := 0
	for i := 22; i >= 11; i-- {
		if out[i] != in[i] {
			errs++
		}
	}
	return errs
}

func eccC0(fr *[4][24]byte) int {
	var in, out [23]byte
	for j := 0; j < 23; j++ {
		in[j] = fr[0][j+1]
	}
	errs := golay2312(in[:], out[:])
	for j := 0; j < 23; j++ {
		fr[0][j+1] = out[j]
	}
	return errs
}

func eccData(fr *[4][24]byte, d *[49]byte) int {
	k := 0
	for j := 23; j > 11; j-- {
		d[k] = fr[0][j]
		k++
	}
	var gin, gout [24]byte
	for j := 0; j < 23; j++ {
		gin[j] = fr[1][j]
	}
	errs := golay2312(gin[:], gout[:])
	for j := 22; j > 10; j-- {
		d[k] = gout[j]
		k++
	}
	for j := 10; j >= 0; j-- {
		d[k] = fr[2][j]
		k++
	}
	for j := 13; j >= 0; j-- {
		d[k] = fr[3][j]
		k++
	}
	return errs
}

func demodulate(fr *[4][24]byte) {
	var pr [24]uint16
	var foo uint16
	for i := 23; i >= 12; i-- {
		foo = foo<<1 | uint16(fr[0][i])
	}
	pr[0] = 16 * foo
	for i := 1; i < 24; i++ {
		v := 173*int(pr[i-1]) + 13849
		pr[i] = uint16(v - 65536*(v/65536))
	}
	for i := 1; i < 24; i++ {
		pr[i] /= 32768
	}
	k := 1
	for j := 22; j >= 0; j-- {
		fr[1][j] ^= byte(pr[k])
		k++
	}
}

// --- parameter decoding (mbelib ambe3600x2450.c) ---

// decodeParms returns 0 for speech, 2 for an erasure, 3 for a tone frame.
func decodeParms(ad *[49]byte, cur, prev *params) int {
	var (
		intkl         [57]int
		cik           [5][18]float32
		flokl, deltal [57]float32
		tl            [57]float32
		gm, ri        [9]float32
		ji            [5]int
		f0            float32
		L             int
		silence       bool
	)
	bit := func(i int) int { return int(ad[i]) }
	cur.repeat = prev.repeat

	b0 := bit(0)<<6 | bit(1)<<5 | bit(2)<<4 | bit(3)<<3 | bit(37)<<2 | bit(38)<<1 | bit(39)
	switch {
	case b0 >= 120 && b0 <= 123:
		return 2
	case b0 == 124 || b0 == 125:
		silence = true
		cur.w0 = float32(2*mPI) / 32
		f0 = 1.0 / 32
		L = 14
		cur.L = 14
		for l := 1; l <= L; l++ {
			cur.Vl[l] = 0
		}
	case b0 == 126 || b0 == 127:
		return 3
	}
	if !silence {
		f0 = ambeW0table[b0]
		cur.w0 = float32(float64(f0) * 2 * mPI)
	}
	unvc := float32(0.2046) / float32(math.Sqrt(float64(cur.w0)))
	if !silence {
		L = ambeLtable[b0]
		cur.L = L
	}

	b1 := bit(4)<<4 | bit(5)<<3 | bit(6)<<2 | bit(7)<<1 | bit(35)
	for l := 1; l <= L; l++ {
		jl := int(float32(l) * 16.0 * f0)
		if !silence {
			cur.Vl[l] = ambeVuv[b1][jl]
		}
	}

	b2 := bit(8)<<4 | bit(9)<<3 | bit(10)<<2 | bit(11)<<1 | bit(36)
	cur.gamma = ambeDg[b2] + 0.5*prev.gamma

	b3 := bit(12)<<8 | bit(13)<<7 | bit(14)<<6 | bit(15)<<5 | bit(16)<<4 | bit(17)<<3 | bit(18)<<2 | bit(19)<<1 | bit(40)
	gm[2], gm[3], gm[4] = ambePRBA24[b3][0], ambePRBA24[b3][1], ambePRBA24[b3][2]
	b4 := bit(20)<<6 | bit(21)<<5 | bit(22)<<4 | bit(23)<<3 | bit(41)<<2 | bit(42)<<1 | bit(43)
	gm[5], gm[6], gm[7], gm[8] = ambePRBA58[b4][0], ambePRBA58[b4][1], ambePRBA58[b4][2], ambePRBA58[b4][3]

	for i := 1; i <= 8; i++ {
		var sum float32
		for m := 1; m <= 8; m++ {
			am := float32(2)
			if m == 1 {
				am = 1
			}
			sum += am * gm[m] * cosf(float32((mPI*float64(m-1)*(float64(i)-0.5))/8))
		}
		ri[i] = sum
	}
	rconst := float32(1 / (2 * mSqrt2))
	cik[1][1] = 0.5 * (ri[1] + ri[2])
	cik[1][2] = rconst * (ri[1] - ri[2])
	cik[2][1] = 0.5 * (ri[3] + ri[4])
	cik[2][2] = rconst * (ri[3] - ri[4])
	cik[3][1] = 0.5 * (ri[5] + ri[6])
	cik[3][2] = rconst * (ri[5] - ri[6])
	cik[4][1] = 0.5 * (ri[7] + ri[8])
	cik[4][2] = rconst * (ri[7] - ri[8])

	b5 := bit(24)<<4 | bit(25)<<3 | bit(26)<<2 | bit(27)<<1 | bit(44)
	b6 := bit(28)<<3 | bit(29)<<2 | bit(30)<<1 | bit(45)
	b7 := bit(31)<<3 | bit(32)<<2 | bit(33)<<1 | bit(46)
	b8 := bit(34)<<2 | bit(47)<<1 | bit(48)

	for i := 1; i <= 4; i++ {
		ji[i] = ambeLmprbl[L][i-1]
	}
	hoc := func(blk int, row []float32) {
		for k := 3; k <= ji[blk]; k++ {
			if k > 6 {
				cik[blk][k] = 0
			} else {
				cik[blk][k] = row[k-3]
			}
		}
	}
	hoc(1, ambeHOCb5[b5][:])
	hoc(2, ambeHOCb6[b6][:])
	hoc(3, ambeHOCb7[b7][:])
	hoc(4, ambeHOCb8[b8][:])

	l := 1
	for i := 1; i <= 4; i++ {
		j0 := ji[i]
		for j := 1; j <= j0; j++ {
			var sum float32
			for k := 1; k <= j0; k++ {
				ak := float32(2)
				if k == 1 {
					ak = 1
				}
				sum += ak * cik[i][k] * cosf(float32((mPI*float64(k-1)*(float64(j)-0.5))/float64(j0)))
			}
			tl[l] = sum
			l++
		}
	}

	if cur.L > prev.L {
		for l := prev.L + 1; l <= cur.L; l++ {
			prev.Ml[l] = prev.Ml[prev.L]
			prev.log2Ml[l] = prev.log2Ml[prev.L]
		}
	}
	prev.log2Ml[0] = prev.log2Ml[1]
	prev.Ml[0] = prev.Ml[1]

	// mbelib reads log2Ml[57] when the previous frame had 56 harmonics: in C that is the next field, PHIl[0],
	// which is always 0 (and its weight is ~0 then).
	plog := func(i int) float32 {
		if i > maxL {
			return 0
		}
		return prev.log2Ml[i]
	}
	var sum43 float32
	for l := 1; l <= cur.L; l++ {
		flokl[l] = (float32(prev.L) / float32(cur.L)) * float32(l)
		intkl[l] = int(flokl[l])
		deltal[l] = flokl[l] - float32(intkl[l])
		sum43 += (1-deltal[l])*plog(intkl[l]) + deltal[l]*plog(intkl[l]+1)
	}
	sum43 = (float32(0.65) / float32(cur.L)) * sum43

	var sum42 float32
	for l := 1; l <= cur.L; l++ {
		sum42 += tl[l]
	}
	sum42 /= float32(cur.L)
	bigGamma := float32(float64(cur.gamma) - 0.5*(math.Log(float64(cur.L))/math.Log(2)) - float64(sum42))

	for l := 1; l <= cur.L; l++ {
		c1 := 0.65 * (1 - deltal[l]) * plog(intkl[l])
		c2 := 0.65 * deltal[l] * plog(intkl[l]+1)
		cur.log2Ml[l] = tl[l] + c1 + c2 - sum43 + bigGamma
		e := float32(math.Exp(float64(float32(0.693) * cur.log2Ml[l])))
		if cur.Vl[l] == 1 {
			cur.Ml[l] = e
		} else {
			cur.Ml[l] = unvc * e
		}
	}
	return 0
}

// --- synthesis (mbelib mbelib.c) ---

func spectralAmpEnhance(cur *params) {
	var rm0, rm1 float32
	var wl [57]float32
	for l := 1; l <= cur.L; l++ {
		rm0 += cur.Ml[l] * cur.Ml[l]
		rm1 += cur.Ml[l] * cur.Ml[l] * cosf(cur.w0*float32(l))
	}
	r2m0, r2m1 := rm0*rm0, rm1*rm1
	for l := 1; l <= cur.L; l++ {
		if cur.Ml[l] == 0 {
			continue
		}
		num := float32(0.96*mPI) * ((r2m0 + r2m1) - 2*rm0*rm1*cosf(cur.w0*float32(l)))
		den := cur.w0 * rm0 * (r2m0 - r2m1)
		wl[l] = float32(math.Sqrt(float64(cur.Ml[l]))) * float32(math.Pow(float64(num/den), 0.25))
		switch {
		case 8*l <= cur.L:
		case wl[l] > 1.2:
			cur.Ml[l] = 1.2 * cur.Ml[l]
		case wl[l] < 0.5:
			cur.Ml[l] = 0.5 * cur.Ml[l]
		default:
			cur.Ml[l] = wl[l] * cur.Ml[l]
		}
	}
	var sum float32
	for l := 1; l <= cur.L; l++ {
		m := cur.Ml[l]
		sum += m * m
	}
	gamma := float32(1)
	if sum != 0 {
		gamma = float32(math.Sqrt(float64(rm0 / sum)))
	}
	for l := 1; l <= cur.L; l++ {
		cur.Ml[l] = gamma * cur.Ml[l]
	}
}

func (d *Decoder) synthesize(out *[n]float32, cur, prev *params) {
	uvq := d.uvQuality
	uvthreshold := float32((2700.0 * mPI) / 4000)
	uvsine := float32(1.3591409 * mE)
	uvrand := float32(2.0)
	var loguvq float32
	if uvq == 1 {
		loguvq = float32(1 / mE)
	} else {
		loguvq = float32(math.Log(float64(uvq)) / float64(uvq))
	}
	uvstep := float32(1.0) / float32(uvq)
	qfactor := loguvq
	uvoffset := (uvstep * float32(uvq-1)) / 2

	numUv := 0
	for l := 1; l <= cur.L; l++ {
		if cur.Vl[l] == 0 {
			numUv++
		}
	}
	cw0, pw0 := cur.w0, prev.w0
	for i := range out {
		out[i] = 0
	}
	var maxl int
	if cur.L > prev.L {
		maxl = cur.L
		for l := prev.L + 1; l <= maxl; l++ {
			prev.Ml[l] = 0
			prev.Vl[l] = 1
		}
	} else {
		maxl = prev.L
		for l := cur.L + 1; l <= maxl; l++ {
			cur.Ml[l] = 0
			cur.Vl[l] = 1
		}
	}
	for l := 1; l <= maxL; l++ {
		cur.PSIl[l] = prev.PSIl[l] + (pw0+cw0)*(float32(l*n)/2)
		if l <= cur.L/4 {
			cur.PHIl[l] = cur.PSIl[l]
		} else {
			cur.PHIl[l] = cur.PSIl[l] + (float32(numUv)*d.randPhase())/float32(cur.L)
		}
	}
	var rphase, rphase2 [64]float32
	for l := 1; l <= maxl; l++ {
		cw0l := cw0 * float32(l)
		pw0l := pw0 * float32(l)
		fl := float32(l)
		switch {
		case cur.Vl[l] == 0 && prev.Vl[l] == 1:
			for i := 0; i < uvq; i++ {
				rphase[i] = d.randPhase()
			}
			for k := 0; k < n; k++ {
				c1 := ws[k+n] * prev.Ml[l] * cosf(pw0l*float32(k)+prev.PHIl[l])
				var c3 float32
				for i := 0; i < uvq; i++ {
					c3 += cosf(cw0*float32(k)*(fl+float32(i)*uvstep-uvoffset) + rphase[i])
					if cw0l > uvthreshold {
						c3 += (cw0l - uvthreshold) * uvrand * d.rand()
					}
				}
				c3 = c3 * uvsine * ws[k] * cur.Ml[l] * qfactor
				out[k] += c1 + c3
			}
		case cur.Vl[l] == 1 && prev.Vl[l] == 0:
			for i := 0; i < uvq; i++ {
				rphase[i] = d.randPhase()
			}
			for k := 0; k < n; k++ {
				c1 := ws[k] * cur.Ml[l] * cosf(cw0l*float32(k-n)+cur.PHIl[l])
				var c3 float32
				for i := 0; i < uvq; i++ {
					c3 += cosf(pw0*float32(k)*(fl+float32(i)*uvstep-uvoffset) + rphase[i])
					if pw0l > uvthreshold {
						c3 += (pw0l - uvthreshold) * uvrand * d.rand()
					}
				}
				c3 = c3 * uvsine * ws[k+n] * prev.Ml[l] * qfactor
				out[k] += c1 + c3
			}
		case cur.Vl[l] == 1 || prev.Vl[l] == 1:
			for k := 0; k < n; k++ {
				c1 := ws[k+n] * prev.Ml[l] * cosf(pw0l*float32(k)+prev.PHIl[l])
				c2 := ws[k] * cur.Ml[l] * cosf(cw0l*float32(k-n)+cur.PHIl[l])
				out[k] += c1 + c2
			}
		default:
			for i := 0; i < uvq; i++ {
				rphase[i] = d.randPhase()
			}
			for i := 0; i < uvq; i++ {
				rphase2[i] = d.randPhase()
			}
			for k := 0; k < n; k++ {
				var c3 float32
				for i := 0; i < uvq; i++ {
					c3 += cosf(pw0*float32(k)*(fl+float32(i)*uvstep-uvoffset) + rphase[i])
					if pw0l > uvthreshold {
						c3 += (pw0l - uvthreshold) * uvrand * d.rand()
					}
				}
				c3 = c3 * uvsine * ws[k+n] * prev.Ml[l] * qfactor
				var c4 float32
				for i := 0; i < uvq; i++ {
					c4 += cosf(cw0*float32(k)*(fl+float32(i)*uvstep-uvoffset) + rphase2[i])
					if cw0l > uvthreshold {
						c4 += (cw0l - uvthreshold) * uvrand * d.rand()
					}
				}
				c4 = c4 * uvsine * ws[k] * cur.Ml[l] * qfactor
				out[k] += c3 + c4
			}
		}
	}
}

func toShort(in *[n]float32, out []int16) {
	for i := 0; i < n; i++ {
		a := 7 * in[i]
		if a > 32760 {
			a = 32760
		} else if a < -32760 {
			a = -32760
		}
		out[i] = int16(a)
	}
}

// DecodeFrame decodes one de-interleaved frame (ambe_fr[4][24] in mbelib's layout) into 160 samples.
func (d *Decoder) DecodeFrame(fr [4][24]byte, out []int16) {
	var ad [49]byte
	d.Errs = eccC0(&fr)
	demodulate(&fr)
	d.Errs2 = d.Errs + eccData(&fr, &ad)
	d.decodeData(&ad, out)
}

func (d *Decoder) decodeData(ad *[49]byte, out []int16) {
	var buf [n]float32
	bad := decodeParms(ad, &d.cur, &d.prev)
	switch {
	case bad == 2 || bad == 3:
		d.cur.repeat = 0
	case d.Errs2 > 3:
		useLastParms(&d.cur, &d.prev)
		d.cur.repeat++
	default:
		d.cur.repeat = 0
	}
	if bad == 0 && d.cur.repeat <= 3 {
		moveParms(&d.cur, &d.prev)
		spectralAmpEnhance(&d.cur)
		d.synthesize(&buf, &d.cur, &d.prevEnh)
		moveParms(&d.cur, &d.prevEnh)
	} else {
		initParms(&d.cur, &d.prev, &d.prevEnh) // silence
	}
	toShort(&buf, out)
}

// DMR de-interleaving schedule for one 72-bit AMBE frame (DSD dmr_const.h, ISC): dibit i's first bit goes to
// fr[rW[i]][rX[i]], its second to fr[rY[i]][rZ[i]].
var (
	rW = [36]int{0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2}
	rX = [36]int{23, 10, 22, 9, 21, 8, 20, 7, 19, 6, 18, 5, 17, 4, 16, 3, 15, 2, 14, 1, 13, 0, 12, 10, 11, 9, 10, 8, 9, 7, 8, 6, 7, 5, 6, 4}
	rY = [36]int{0, 2, 0, 2, 0, 2, 0, 2, 0, 3, 0, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3, 1, 3}
	rZ = [36]int{5, 3, 4, 2, 3, 1, 2, 0, 1, 13, 0, 12, 22, 11, 21, 10, 20, 9, 19, 8, 18, 7, 17, 6, 16, 5, 15, 4, 14, 3, 13, 2, 12, 1, 11, 0}
)

// Deinterleave turns 72 on-air bits (one byte per bit, in order) into mbelib's frame layout.
func Deinterleave(bits []byte) [4][24]byte {
	var fr [4][24]byte
	for i := 0; i < 36; i++ {
		fr[rW[i]][rX[i]] = bits[2*i] & 1
		fr[rY[i]][rZ[i]] = bits[2*i+1] & 1
	}
	return fr
}

// DecodeDMR decodes one 72-bit DMR AMBE frame (bits one per byte) into 160 samples.
func (d *Decoder) DecodeDMR(bits []byte, out []int16) { d.DecodeFrame(Deinterleave(bits), out) }
