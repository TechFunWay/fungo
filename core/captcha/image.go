package captcha

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math/rand"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// RenderPNG 把验证码画成 PNG：浅色底、深色字符、随机位置与干扰线。
// 先在小画布上绘制再放大两倍，basicfont 的 7x13 字形在 200x64 下也清晰。
func RenderPNG(code string, width, height int) ([]byte, error) {
	if width < 100 {
		width = 200
	}
	if height < 40 {
		height = 64
	}
	smallWidth, smallHeight := width/2, height/2
	canvas := image.NewRGBA(image.Rect(0, 0, smallWidth, smallHeight))
	background := color.RGBA{
		R: uint8(244 + rand.Intn(10)),
		G: uint8(247 + rand.Intn(8)),
		B: uint8(250 + rand.Intn(6)),
		A: 255,
	}
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: background}, image.Point{}, draw.Src)

	face := basicfont.Face7x13
	step := (smallWidth - 16) / max(1, len(code))
	for index, char := range code {
		x := 8 + index*step + rand.Intn(4) - 2
		y := smallHeight/2 + 6 + rand.Intn(8) - 4
		ink := color.RGBA{
			R: uint8(20 + rand.Intn(90)),
			G: uint8(20 + rand.Intn(90)),
			B: uint8(20 + rand.Intn(90)),
			A: 255,
		}
		drawer := &font.Drawer{
			Dst:  canvas,
			Src:  image.NewUniform(ink),
			Face: face,
			Dot:  fixed.P(x, y),
		}
		drawer.DrawString(string(char))
	}
	// 干扰线画在小图上，放大后仍然连贯。
	for i := 0; i < 3; i++ {
		lineColor := color.RGBA{
			R: uint8(120 + rand.Intn(100)),
			G: uint8(120 + rand.Intn(100)),
			B: uint8(120 + rand.Intn(100)),
			A: 255,
		}
		drawLine(canvas,
			rand.Intn(smallWidth), rand.Intn(smallHeight),
			rand.Intn(smallWidth), rand.Intn(smallHeight), lineColor)
	}

	result := image.NewRGBA(image.Rect(0, 0, width, height))
	xdraw.NearestNeighbor.Scale(result, result.Bounds(), canvas, canvas.Bounds(), draw.Over, nil)

	for i := 0; i < width*height/160; i++ {
		dot := color.RGBA{
			R: uint8(rand.Intn(200)),
			G: uint8(rand.Intn(200)),
			B: uint8(rand.Intn(200)),
			A: 255,
		}
		result.Set(rand.Intn(width), rand.Intn(height), dot)
	}

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, result); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// drawLine 是 Bresenham 画线，避免为一条干扰线引入绘图库。
func drawLine(img *image.RGBA, x0, y0, x1, y1 int, c color.Color) {
	dx := abs(x1 - x0)
	dy := -abs(y1 - y0)
	sx, sy := 1, 1
	if x0 > x1 {
		sx = -1
	}
	if y0 > y1 {
		sy = -1
	}
	err := dx + dy
	for {
		if image.Pt(x0, y0).In(img.Bounds()) {
			img.Set(x0, y0, c)
		}
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

func abs(value int) int {
	if value < 0 {
		return -value
	}
	return value
}
