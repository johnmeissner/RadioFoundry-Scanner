# Third-party code

## mbelib

`internal/ambe` is a Go port of the AMBE 3600x2450 decoder, the MBE synthesis and the Golay error correction of
[mbelib](https://github.com/szechyjs/mbelib) 1.3.0; `internal/ambe/tables.go` is converted from its tables.

```
Copyright (C) 2010 mbelib Author
GPG Key ID: 0xEA5EFE2C (9E7A 5527 9CDC EBF7 BF1B  D772 4F98 E863 EA5E FE2C)

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND ISC DISCLAIMS ALL WARRANTIES WITH
REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY
AND FITNESS.  IN NO EVENT SHALL ISC BE LIABLE FOR ANY SPECIAL, DIRECT,
INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM
LOSS OF USE, DATA OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE
OR OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR
PERFORMANCE OF THIS SOFTWARE.
```

mbelib's own notice applies here too: it is a software implementation of vocoder algorithms that may be covered by
patents in some countries; check before you use it where that matters.

The port is checked against mbelib itself: `internal/ambe/testdata` holds 300 frames and mbelib's output for
them, and `TestGolden` requires the Go decoder to match it (it does, at about 110 dB SNR). To rerun the full
comparison, build `internal/ambe/testdata/mbelib_harness.c` against mbelib (`gcc -O2 -I$MBELIB -Drand=test_rand mbelib_harness.c $MBELIB/{mbelib,ambe3600x2450,ecc}.c -lm`) and run `MBELIB_HARNESS=./a.out go test ./internal/ambe`.

## DSD

The DMR AMBE de-interleaving schedule (`rW`, `rX`, `rY`, `rZ` in `internal/ambe/ambe.go`) is from
[DSD](https://github.com/szechyjs/dsd) (`include/dmr_const.h`).

```
Copyright (C) 2010 DSD Author
GPG Key ID: 0x3F1D7FD0 (74EF 430D F7F2 0A48 FCE6  F630 FAA2 635D 3F1D 7FD0)

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND ISC DISCLAIMS ALL WARRANTIES WITH
REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY
AND FITNESS.  IN NO EVENT SHALL ISC BE LIABLE FOR ANY SPECIAL, DIRECT,
INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM
LOSS OF USE, DATA OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE
OR OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR
PERFORMANCE OF THIS SOFTWARE.
```

## RadioFoundry

The DMR data handling in `internal/dmr/data.go` and `build.go` follows RadioFoundry's `core/hotspot/dmrDataFrame.c`
(the rate 3/4 trellis tables and Viterbi decoder, rate 1 layout) and `core/dmr/dmrData.c` (CRCs, packet headers,
UDP header compression ports, ETSI / UDT / IP / TMS text formats), ported to Go.

```
SPDX-License-Identifier: MIT
Copyright (c) 2026 The RadioFoundry Authors
```

## Specifications

The DMR link control, BPTC(196,96), RS(12,9), embedded LC and talker alias code in `internal/dmr` is written from
ETSI TS 102 361-1 and -2. The MMDVM modem protocol and the debug link follow RadioFoundry's specifications
(`docs/spec/mmdvm-protocol.md`, `docs/spec/debuglink.md`, MIT).
