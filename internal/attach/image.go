package attach

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	_ "image/gif" // registers the GIF decoder
	"image/jpeg"
	"image/png"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder
)

var errImage = errors.New("image can't be decoded")

// imageSlots bounds concurrent decodes; each can hold a MaxPixels bitmap.
var imageSlots = make(chan struct{}, 2)

func openImage(ctx context.Context, data []byte, res Result, lim Limits) (Result, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Result{}, errImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxPixels/cfg.Height {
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
	w, h := fit(img.Bounds().Dx(), img.Bounds().Dy(), lim.MaxImageSide)
	alpha := !opaque(img)
	for quality := 85; ; {
		out := scale(img, w, h, alpha)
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
		// Lower quality first, then size.
		if !alpha && quality > 55 {
			quality -= 15
		} else {
			w, h = max(1, w*3/4), max(1, h*3/4)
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
