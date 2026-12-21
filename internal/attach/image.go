package attach

import (
	"bytes"
	"context"
	"errors"
	"image"
	colour "image/color" //nolint:misspell // the standard library path is spelled color
	"image/draw"
	_ "image/gif" // registers the GIF decoder
	"image/jpeg"
	"image/png"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder
)

var errImage = errors.New("image can't be decoded")

// imageSlots bounds concurrent decodes; one decode can hold a decoded bitmap
// of up to four bytes per MaxPixels.
var imageSlots = make(chan struct{}, 1)

// bytesPerPixel is what the decoder holds per pixel for a colour model, never
// less than four so MaxPixels stays a cap on pixels as well.
func bytesPerPixel(m colour.Model) int {
	switch m {
	case colour.RGBA64Model, colour.NRGBA64Model:
		return 8
	}
	return 4
}

// progressiveJPEGBytesPerPixel is what image/jpeg holds per pixel while it
// decodes a progressive JPEG: a 4-byte coefficient for every sample of every
// component (12 for 4:4:4, 6 for 4:2:0, 16 for CMYK), which dwarfs the output.
// It returns 0 for anything that is not a progressive JPEG it can read.
func progressiveJPEGBytesPerPixel(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0
	}
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xff {
			return 0
		}
		m := data[i+1]
		if m == 0xff { // fill byte
			i++
			continue
		}
		if m == 0xd8 || m == 0x01 || (m >= 0xd0 && m <= 0xd7) { // no length
			i += 2
			continue
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if m == 0xc2 || m == 0xc6 || m == 0xca || m == 0xce { // progressive frame
			seg := data[i+4:]
			if n < 8 || len(seg) < n-2 {
				return 0
			}
			nc := int(seg[5])
			if nc == 0 || n < 8+3*nc {
				return 0
			}
			hmax, vmax := 1, 1
			for c := 0; c < nc; c++ {
				hmax, vmax = max(hmax, int(seg[7+3*c]>>4)), max(vmax, int(seg[7+3*c]&15))
			}
			samples := 0 // samples per pixel, in units of 1/(hmax*vmax)
			for c := 0; c < nc; c++ {
				samples += int(seg[7+3*c]>>4) * int(seg[7+3*c]&15)
			}
			return max(4, (4*samples+hmax*vmax-1)/(hmax*vmax))
		}
		if m == 0xc0 || m == 0xc1 || m == 0xda { // baseline frame, or scan data
			return 0
		}
		i += 2 + n
	}
	return 0
}

func openImage(ctx context.Context, data []byte, res Result, lim Limits) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, lim.DecodeTimeout)
	defer cancel()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Result{}, errImage
	}
	bpp := bytesPerPixel(cfg.ColorModel)
	if p := progressiveJPEGBytesPerPixel(data); p > bpp {
		bpp = p
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxPixels/cfg.Height ||
		cfg.Width*cfg.Height > lim.MaxPixels*4/bpp {
		return Result{}, errors.New("image has too many pixels")
	}
	select {
	case imageSlots <- struct{}{}:
		defer func() { <-imageSlots }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Result{}, errImage
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	w, h := fit(img.Bounds().Dx(), img.Bounds().Dy(), lim.MaxImageSide)
	alpha := !opaque(img)
	// Each smaller size is scaled from the last, smaller image, not the source.
	out := scale(img, w, h, alpha)
	img = nil
	for quality := 85; ; {
		var buf bytes.Buffer
		if alpha {
			res.MIME, err = "image/png", png.Encode(&buf, out)
		} else {
			res.MIME, err = "image/jpeg", jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality})
		}
		if err != nil {
			return Result{}, errImage
		}
		if buf.Len() <= lim.MaxImageBytes || (w <= 1 && h <= 1) {
			res.Kind, res.Bytes = Image, buf.Bytes()
			return res, nil
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		// Lower quality first, then size.
		if !alpha && quality > 55 {
			quality -= 15
		} else {
			w, h = max(1, w*3/4), max(1, h*3/4)
			out = scale(out, w, h, alpha)
		}
	}
}

// fit shrinks (w,h) so the long side is at most side; it never enlarges.
func fit(w, h, side int) (int, int) {
	long := max(w, h)
	if long <= side {
		return w, h
	}
	return max(1, w*side/long), max(1, h*side/long)
}

func opaque(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	return true
}

func scale(src image.Image, w, h int, alpha bool) image.Image {
	if alpha {
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Over, nil)
		return dst
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Over, nil)
	return dst
}
