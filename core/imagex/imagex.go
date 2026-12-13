// Package imagex 是图片缩放/缩略图的薄封装：上传后按最大边缩到目标尺寸，
// 统一输出 JPEG（照片）或 PNG（保留透明），并先解码头信息挡住解压炸弹。
//
//	data, contentType, err := imagex.Resize(raw, imagex.Options{MaxWidth: 1600, MaxHeight: 1600})
//	thumb, _, err := imagex.Thumbnail(raw, 320)
//
// 支持 JPEG/PNG/GIF（取第一帧）与 WebP；不做裁剪、水印、格式转换矩阵，
// 这些属于业务选择。
package imagex

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // 注册 WebP 解码器
)

// Options 控制缩放行为。
type Options struct {
	// MaxWidth/MaxHeight 是目标最大边；两者都为 0 时默认 1600。
	MaxWidth  int
	MaxHeight int
	// MaxSourceBytes 是输入字节上限，默认 20MiB。
	MaxSourceBytes int64
	// MaxPixels 是解码前允许的最大像素数（防解压炸弹），默认 4000 万。
	MaxPixels int
	// Quality 是 JPEG 输出质量，默认 82。
	Quality int
	// Format 是输出格式：auto（默认，PNG 保持 PNG，其余转 JPEG）/ jpeg / png。
	Format string
}

func (o Options) withDefaults() Options {
	if o.MaxWidth <= 0 && o.MaxHeight <= 0 {
		o.MaxWidth, o.MaxHeight = 1600, 1600
	}
	if o.MaxWidth <= 0 {
		o.MaxWidth = o.MaxHeight
	}
	if o.MaxHeight <= 0 {
		o.MaxHeight = o.MaxWidth
	}
	if o.MaxSourceBytes <= 0 {
		o.MaxSourceBytes = 20 << 20
	}
	if o.MaxPixels <= 0 {
		o.MaxPixels = 40_000_000
	}
	if o.Quality <= 0 || o.Quality > 100 {
		o.Quality = 82
	}
	if o.Format == "" {
		o.Format = "auto"
	}
	return o
}

// Thumbnail 是 Resize 的快捷方式：最大边 max，输出格式 auto。
func Thumbnail(src []byte, max int) ([]byte, string, error) {
	return Resize(src, Options{MaxWidth: max, MaxHeight: max})
}

// Resize 按最大边等比缩放，不放大；返回输出字节与 Content-Type。
func Resize(src []byte, opts Options) ([]byte, string, error) {
	opts = opts.withDefaults()
	if int64(len(src)) == 0 {
		return nil, "", fmt.Errorf("图片内容为空")
	}
	if int64(len(src)) > opts.MaxSourceBytes {
		return nil, "", fmt.Errorf("图片超过 %d MB 上限", opts.MaxSourceBytes>>20)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, "", fmt.Errorf("无法识别图片格式")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", fmt.Errorf("图片尺寸不合法")
	}
	if int64(cfg.Width)*int64(cfg.Height) > int64(opts.MaxPixels) {
		return nil, "", fmt.Errorf("图片像素数超过上限（%d 万）", opts.MaxPixels/10000)
	}

	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, "", fmt.Errorf("解码图片失败: %w", err)
	}
	width, height := fit(cfg.Width, cfg.Height, opts.MaxWidth, opts.MaxHeight)
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)

	outFormat := opts.Format
	if outFormat == "auto" {
		if format == "png" || format == "webp" {
			outFormat = "png" // WebP 可能带透明通道，转 PNG 保真
		} else {
			outFormat = "jpeg"
		}
	}
	var buf bytes.Buffer
	switch outFormat {
	case "jpeg":
		flatten := image.NewRGBA(dst.Bounds())
		draw.Draw(flatten, flatten.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(flatten, flatten.Bounds(), dst, image.Point{}, draw.Over)
		if err := jpeg.Encode(&buf, flatten, &jpeg.Options{Quality: opts.Quality}); err != nil {
			return nil, "", fmt.Errorf("编码 JPEG 失败: %w", err)
		}
		return buf.Bytes(), "image/jpeg", nil
	case "png":
		if err := png.Encode(&buf, dst); err != nil {
			return nil, "", fmt.Errorf("编码 PNG 失败: %w", err)
		}
		return buf.Bytes(), "image/png", nil
	default:
		return nil, "", fmt.Errorf("不支持的输出格式：%s", outFormat)
	}
}

// fit 计算等比缩放后的尺寸；已经小于目标时保持原尺寸，不放大。
func fit(width, height, maxW, maxH int) (int, int) {
	if width <= maxW && height <= maxH {
		return width, height
	}
	ratioW := float64(maxW) / float64(width)
	ratioH := float64(maxH) / float64(height)
	ratio := ratioW
	if ratioH < ratio {
		ratio = ratioH
	}
	w := int(float64(width) * ratio)
	h := int(float64(height) * ratio)
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h
}
