package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // Register WebP with image.Decode.
)

const (
	maxReviewImages     = 4
	maxReviewImageBytes = 2 << 20
	maxReviewPixels     = 1_000_000
	maxReviewEdge       = 1600
	maxSourcePixels     = 16_000_000
)

// Bound concurrent pixel buffers independently of cloud inference capacity.
var imageDecodeSlot = make(chan struct{}, 1)

func supportedImage(kind string) bool {
	return kind == "image/png" || kind == "image/jpeg" || kind == "image/webp"
}

func imageFormat(data []byte) string {
	kind := http.DetectContentType(data)
	if supportedImage(kind) {
		return kind
	}
	return ""
}

func (e *bodyEvidence) image(data []byte) ([]byte, string) {
	kind := imageFormat(data)
	if kind == "" {
		return nil, "image_unreadable"
	}
	if len(e.input.Images) >= maxReviewImages {
		e.partial("image_count")
		return []byte("[additional image omitted]"), ""
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "image_unreadable"
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 ||
		cfg.Width > maxSourcePixels/cfg.Height {
		return nil, "image_dimensions"
	}
	orientation, gps := imageMetadata(exifPayload(kind, data))
	if gps {
		e.input.LocationMetadata = true
	}
	select {
	case imageDecodeSlot <- struct{}{}:
		defer func() { <-imageDecodeSlot }()
	case <-e.done:
		return nil, "review_canceled"
	}
	encoded, err := resizeForReview(data, kind, cfg, orientation)
	if err != nil {
		return nil, "image_unreadable"
	}
	e.input.Images = append(e.input.Images, base64.StdEncoding.EncodeToString(encoded))
	return fmt.Appendf(nil, "[image %d: %s, %dx%d, %d bytes]", len(e.input.Images),
		kind, cfg.Width, cfg.Height, len(data)), ""
}

func resizeForReview(
	data []byte,
	kind string,
	cfg image.Config,
	orientation uint16,
) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	w, h := cfg.Width, cfg.Height
	scale := min(1.0, math.Sqrt(maxReviewPixels/float64(w*h)), maxReviewEdge/float64(max(w, h)))
	dst := image.NewRGBA(
		image.Rect(0, 0, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))),
	)
	// CatmullRom needs 32 bytes per intermediate pixel. Avoid that scratch
	// buffer for large photos while retaining detail on smaller screenshots.
	var scaler draw.Interpolator = draw.CatmullRom
	if dst.Bounds().Dx()*h > 2*maxReviewPixels {
		scaler = draw.ApproxBiLinear
	}
	scaler.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	dst = orientPreview(dst, orientation)
	var out bytes.Buffer
	if kind != "image/jpeg" {
		if err := png.Encode(&out, dst); err != nil {
			return nil, err
		}
		if out.Len() <= maxReviewImageBytes {
			return out.Bytes(), nil
		}
		out.Reset()
	}
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	if out.Len() > maxReviewImageBytes {
		return nil, errScanOversize
	}
	return out.Bytes(), nil
}

// JPEG wraps the TIFF directory in an APP1 segment. PNG and WebP use
// dedicated chunks and may omit the six-byte Exif prefix.
func exifPayload(kind string, data []byte) []byte {
	switch kind {
	case "image/jpeg":
		for pos := 2; pos+4 <= len(data) && data[pos] == 0xff; {
			tag := data[pos+1]
			length := int(binary.BigEndian.Uint16(data[pos+2:]))
			if tag == 0xda || length < 2 || length > len(data)-pos-2 {
				return nil
			}
			segment := data[pos+4 : pos+2+length]
			if tag == 0xe1 && bytes.HasPrefix(segment, []byte("Exif\x00\x00")) {
				return segment[6:]
			}
			pos += 2 + length
		}
	case "image/png":
		for pos := 8; pos+12 <= len(data); {
			length := binary.BigEndian.Uint32(data[pos:])
			if uint64(length) > uint64(len(data)-pos-12) {
				return nil
			}
			if string(data[pos+4:pos+8]) == "eXIf" {
				return data[pos+8 : pos+8+int(length)]
			}
			pos += 12 + int(length)
		}
	case "image/webp":
		for pos := 12; pos+8 <= len(data); {
			length := binary.LittleEndian.Uint32(data[pos+4:])
			if uint64(length) > uint64(len(data)-pos-8) {
				return nil
			}
			if string(data[pos:pos+4]) == "EXIF" {
				return bytes.TrimPrefix(data[pos+8:pos+8+int(length)], []byte("Exif\x00\x00"))
			}
			pos += 8 + int(length) + int(length%2)
		}
	}
	return nil
}

// Only read fixed-width entries from the primary EXIF directory. Never
// follow pointers to thumbnails or transmit the metadata with the preview.
func imageMetadata(tiff []byte) (orientation uint16, gps bool) {
	if len(tiff) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(tiff[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 0, false
	}
	offset := order.Uint32(tiff[4:])
	if uint64(offset)+2 > uint64(len(tiff)) {
		return 0, false
	}
	dir := tiff[offset:]
	count := order.Uint16(dir)
	dir = dir[2:]
	for count > 0 && len(dir) >= 12 {
		switch order.Uint16(dir) {
		case 0x112:
			if order.Uint16(dir[2:]) == 3 && order.Uint32(dir[4:]) == 1 {
				orientation = order.Uint16(dir[8:])
			}
		case 0x8825:
			gps = true
		}
		dir = dir[12:]
		count--
	}
	return orientation, gps
}

func orientPreview(src *image.RGBA, orientation uint16) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	bounds := src.Bounds()
	if orientation >= 5 {
		bounds = image.Rect(0, 0, h, w)
	}
	dst := image.NewRGBA(bounds)
	for y := range h {
		for x := range w {
			u, v := x, y
			switch orientation {
			case 2, 3, 7, 8:
				u = w - 1 - x
			}
			switch orientation {
			case 3, 4, 6, 7:
				v = h - 1 - y
			}
			if orientation >= 5 {
				u, v = v, u
			}
			dst.SetRGBA(u, v, src.RGBAAt(x, y))
		}
	}
	return dst
}
