package services

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// Batas avatar. Ukuran file dicek di controller sebelum dibaca penuh;
// batas piksel di sini mencegah decompression bomb (file kecil yang
// mengembang jadi bitmap raksasa saat di-decode).
const (
	MaxAvatarBytes  = 2 << 20 // 2 MiB
	maxAvatarPixels = 25_000_000
	maxAvatarSide   = 8192
	avatarSize      = 512
	avatarQuality   = 85
)

var (
	ErrAvatarTooLarge    = errors.New("ukuran foto maksimal 2 MB")
	ErrAvatarInvalidType = errors.New("format foto harus JPEG, PNG, atau WebP")
	ErrAvatarTooManyPx   = errors.New("dimensi foto terlalu besar")
)

// ProcessAvatar memvalidasi isi file (bukan ekstensi/Content-Type dari
// klien), crop tengah menjadi persegi, resize maksimal 512x512, lalu
// re-encode ke JPEG. Re-encode membuang EXIF/metadata dan menetralkan
// payload non-gambar yang menempel di file asli.
func ProcessAvatar(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, ErrAvatarInvalidType
	}
	if len(data) > MaxAvatarBytes {
		return nil, ErrAvatarTooLarge
	}

	format, err := sniffImageFormat(data)
	if err != nil {
		return nil, err
	}

	// DecodeConfig dulu: baca dimensi dari header sebelum decode penuh,
	// supaya gambar bomb ditolak sebelum mengalokasikan bitmap besar.
	cfg, err := decodeConfig(format, data)
	if err != nil {
		return nil, ErrAvatarInvalidType
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxAvatarSide || cfg.Height > maxAvatarSide ||
		int64(cfg.Width)*int64(cfg.Height) > maxAvatarPixels {
		return nil, ErrAvatarTooManyPx
	}

	img, err := decodeImage(format, data)
	if err != nil {
		return nil, ErrAvatarInvalidType
	}

	square := centerCropSquare(img)
	outSize := square.Bounds().Dx()
	if outSize > avatarSize {
		outSize = avatarSize
	}

	// Gambar di atas latar putih: JPEG tidak punya alpha, area transparan
	// PNG/WebP tidak boleh jadi hitam.
	dst := image.NewRGBA(image.Rect(0, 0, outSize, outSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	if square.Bounds().Dx() == outSize {
		draw.Draw(dst, dst.Bounds(), square, square.Bounds().Min, draw.Over)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), square, square.Bounds(), draw.Over, nil)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: avatarQuality}); err != nil {
		return nil, fmt.Errorf("encode avatar: %w", err)
	}
	return buf.Bytes(), nil
}

// sniffImageFormat memeriksa magic bytes, bukan nama file.
func sniffImageFormat(data []byte) (string, error) {
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "jpeg", nil
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		return "png", nil
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "webp", nil
	default:
		return "", ErrAvatarInvalidType
	}
}

func decodeConfig(format string, data []byte) (image.Config, error) {
	r := bytes.NewReader(data)
	switch format {
	case "jpeg":
		return jpeg.DecodeConfig(r)
	case "png":
		return png.DecodeConfig(r)
	case "webp":
		return webp.DecodeConfig(r)
	}
	return image.Config{}, ErrAvatarInvalidType
}

func decodeImage(format string, data []byte) (image.Image, error) {
	r := bytes.NewReader(data)
	switch format {
	case "jpeg":
		return jpeg.Decode(r)
	case "png":
		return png.Decode(r)
	case "webp":
		return webp.Decode(r)
	}
	return nil, ErrAvatarInvalidType
}

func centerCropSquare(img image.Image) image.Image {
	b := img.Bounds()
	side := b.Dx()
	if b.Dy() < side {
		side = b.Dy()
	}
	x0 := b.Min.X + (b.Dx()-side)/2
	y0 := b.Min.Y + (b.Dy()-side)/2
	rect := image.Rect(x0, y0, x0+side, y0+side)

	// Salin ke RGBA baru agar tidak bergantung pada tipe konkret hasil
	// decode (YCbCr/NRGBA/dll) dan bounds mulai dari (0,0).
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(out, out.Bounds(), img, rect.Min, draw.Src)
	return out
}
