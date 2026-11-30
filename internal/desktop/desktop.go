// Package desktop has the Windows desktop pieces: the notification area (tray) icon, starting at logon, an
// error box for a program without a console, and attaching to the console it was started from.
package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// MenuState is what the tray menu shows.
type MenuState struct {
	Tooltip   string
	Connected bool
}

// Callbacks are what the tray menu does.
type Callbacks struct {
	Open       func()
	Connect    func()
	Disconnect func()
	Exit       func()
	State      func() MenuState
}

// iconPNG draws the tray icon: an amber dot with radio waves.
func iconPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	amber := color.NRGBA{0xF0, 0xA6, 0x3A, 0xFF}
	c := float64(size) / 2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx, dy := float64(x)+0.5-c, float64(y)+0.5-c
			r := math.Hypot(dx, dy)
			ang := math.Atan2(dy, dx)
			on := r < float64(size)*0.13
			for _, ring := range []float64{0.28, 0.43} {
				w := float64(size) * 0.055
				if math.Abs(r-float64(size)*ring) < w && (math.Abs(ang) < 0.75 || math.Abs(ang) > math.Pi-0.75) {
					on = true
				}
			}
			if on {
				img.SetNRGBA(x, y, amber)
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
