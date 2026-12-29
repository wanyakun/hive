package fsview

import (
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MediaKind identifies previewable multimedia categories.
type MediaKind string

const (
	MediaNone  MediaKind = ""
	MediaImage MediaKind = "image"
	MediaVideo MediaKind = "video"
	MediaAudio MediaKind = "audio"
	MediaPDF   MediaKind = "pdf"
)

// DetectMediaKind inspects the filename extension to classify multimedia files.
func DetectMediaKind(path string) MediaKind {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".tif", ".tiff", ".heic", ".heif":
		return MediaImage
	case ".mp4", ".mov", ".m4v", ".webm", ".mkv", ".avi":
		return MediaVideo
	case ".mp3", ".wav", ".m4a", ".aac", ".flac", ".ogg", ".opus":
		return MediaAudio
	case ".pdf":
		return MediaPDF
	default:
		return MediaNone
	}
}

// MediaPreview holds decoded visual terminal rows and metadata for image/video/audio/PDF files.
type MediaPreview struct {
	Kind       MediaKind
	AbsPath    string
	Format     string
	SizeBytes  int64
	WidthPx    int
	HeightPx   int
	MetaLines  []string
	CanvasRows []string // 24-bit TrueColor ANSI half-block (`▀`) pixel preview rows
}

// RenderImageHalfBlock converts any Go `image.Image` into crisp 24-bit TrueColor ANSI
// Unicode half-block (`▀`) rows (each cell packs 2 vertical pixels: upper=fg, lower=bg).
func RenderImageHalfBlock(img image.Image, maxCols, maxRows int) []string {
	if img == nil || maxCols < 4 || maxRows < 2 {
		return nil
	}
	bounds := img.Bounds()
	srcW := bounds.Dx()
	srcH := bounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil
	}

	targetMaxPxW := maxCols
	targetMaxPxH := maxRows * 2

	scaleW := float64(targetMaxPxW) / float64(srcW)
	scaleH := float64(targetMaxPxH) / float64(srcH)
	scale := scaleW
	if scaleH < scale {
		scale = scaleH
	}
	if scale > 1.0 {
		scale = 1.0
	}

	outW := int(float64(srcW) * scale)
	outH := int(float64(srcH) * scale)
	if outW < 2 {
		outW = 2
	}
	if outH < 2 {
		outH = 2
	}
	if outH%2 != 0 {
		outH++
	}

	sampleRGB := func(x, y int) (uint8, uint8, uint8) {
		sx0 := bounds.Min.X + (x * srcW / outW)
		sx1 := bounds.Min.X + ((x + 1) * srcW / outW)
		sy0 := bounds.Min.Y + (y * srcH / outH)
		sy1 := bounds.Min.Y + ((y + 1) * srcH / outH)
		if sx1 <= sx0 {
			sx1 = sx0 + 1
		}
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sx1 > bounds.Max.X {
			sx1 = bounds.Max.X
		}
		if sy1 > bounds.Max.Y {
			sy1 = bounds.Max.Y
		}
		// Box-average up to 4x4 grid inside source pixel block for crisp downscaling.
		stepX := maxInt(1, (sx1-sx0)/4)
		stepY := maxInt(1, (sy1-sy0)/4)
		var rSum, gSum, bSum, cnt uint64
		for py := sy0; py < sy1; py += stepY {
			for px := sx0; px < sx1; px += stepX {
				r, g, b, a := img.At(px, py).RGBA()
				// Alpha-composite onto dark terminal canvas (#14161A) so transparent PNGs look crisp.
				alpha := uint64(a >> 8)
				inv := 255 - alpha
				cr := ((uint64(r>>8) * alpha) + (20 * inv)) / 255
				cg := ((uint64(g>>8) * alpha) + (22 * inv)) / 255
				cb := ((uint64(b>>8) * alpha) + (26 * inv)) / 255
				rSum += cr
				gSum += cg
				bSum += cb
				cnt++
			}
		}
		if cnt == 0 {
			return 20, 22, 26
		}
		return uint8(rSum / cnt), uint8(gSum / cnt), uint8(bSum / cnt)
	}

	rows := make([]string, 0, outH/2)
	for row := 0; row < outH; row += 2 {
		var sb strings.Builder
		sb.Grow(outW * 28)
		for col := 0; col < outW; col++ {
			r1, g1, b1 := sampleRGB(col, row)
			r2, g2, b2 := sampleRGB(col, minInt(outH-1, row+1))
			fmt.Fprintf(&sb, "\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀", r1, g1, b1, r2, g2, b2)
		}
		sb.WriteString(ansiReset)
		rows = append(rows, sb.String())
	}
	return rows
}

func decodeImageWithFallback(absPath string) (image.Image, string, error) {
	if f, err := os.Open(absPath); err == nil {
		img, format, derr := image.Decode(f)
		_ = f.Close()
		if derr == nil && img != nil {
			return img, strings.ToUpper(format), nil
		}
	}

	// macOS native `sips` fallback decodes WebP, HEIC, TIFF, BMP, ICO, PSD, etc. cleanly to PNG.
	if runtime.GOOS == "darwin" {
		tmpDir, err := os.MkdirTemp("", "hive-img-*")
		if err == nil {
			defer os.RemoveAll(tmpDir)
			outPng := filepath.Join(tmpDir, "preview.png")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/usr/bin/sips", "-s", "format", "png", absPath, "--out", outPng)
			if runErr := cmd.Run(); runErr == nil {
				if f, oerr := os.Open(outPng); oerr == nil {
					img, _, derr := image.Decode(f)
					_ = f.Close()
					if derr == nil && img != nil {
						ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(absPath)), ".")
						if ext == "" {
							ext = "IMG"
						}
						return img, ext, nil
					}
				}
			}
		}
	}

	return nil, "", fmt.Errorf("无法解码图片文件")
}

func extractMacOSQuickLookThumbnail(absPath string) (image.Image, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("quicklook thumbnail only on macOS")
	}
	tmpDir, err := os.MkdirTemp("", "hive-ql-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/qlmanage", "-t", "-s", "512", "-o", tmpDir, absPath)
	_ = cmd.Run()

	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return nil, err
	}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".png") {
			f, oerr := os.Open(filepath.Join(tmpDir, ent.Name()))
			if oerr != nil {
				continue
			}
			img, _, derr := image.Decode(f)
			_ = f.Close()
			if derr == nil && img != nil {
				return img, nil
			}
		}
	}
	return nil, fmt.Errorf("未生成缩略图")
}

func probeAudioMeta(absPath string) []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/afinfo", absPath).Output()
	if err != nil {
		return nil
	}
	var meta []string
	for _, line := range strings.Split(string(out), "\n") {
		tr := strings.TrimSpace(line)
		if strings.HasPrefix(tr, "estimated duration:") ||
			strings.HasPrefix(tr, "Data format:") ||
			strings.HasPrefix(tr, "bit rate:") {
			meta = append(meta, tr)
		}
	}
	return meta
}

// BuildMediaPreview generates a rich terminal visual & metadata preview for image/video/audio/PDF files.
func BuildMediaPreview(absPath string, maxCols, maxRows int) (*MediaPreview, error) {
	fi, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}
	kind := DetectMediaKind(absPath)
	if kind == MediaNone {
		return nil, fmt.Errorf("非多媒体文件")
	}
	ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(absPath)), ".")
	mp := &MediaPreview{
		Kind:      kind,
		AbsPath:   absPath,
		Format:    ext,
		SizeBytes: fi.Size(),
	}

	canvasCols := maxInt(16, minInt(maxCols-4, 96))
	canvasRows := maxInt(8, minInt(maxRows-8, 28))

	switch kind {
	case MediaImage:
		if img, fmtName, derr := decodeImageWithFallback(absPath); derr == nil && img != nil {
			b := img.Bounds()
			mp.WidthPx = b.Dx()
			mp.HeightPx = b.Dy()
			if fmtName != "" {
				mp.Format = fmtName
			}
			mp.CanvasRows = RenderImageHalfBlock(img, canvasCols, canvasRows)
			mp.MetaLines = []string{
				fmt.Sprintf("格式: %s  ·  分辨率: %d × %d  ·  大小: %s  ·  修改时间: %s",
					mp.Format, mp.WidthPx, mp.HeightPx, FormatByteSize(fi.Size()), fi.ModTime().Format("2006-01-02 15:04")),
			}
		} else {
			mp.MetaLines = []string{
				fmt.Sprintf("图片文件 (%s · %s) · 按 [v/Space] 使用系统 Quick Look 预览", ext, FormatByteSize(fi.Size())),
			}
		}
	case MediaVideo, MediaPDF:
		label := "视频文件"
		if kind == MediaPDF {
			label = "PDF 文档"
		}
		mp.MetaLines = []string{
			fmt.Sprintf("%s (%s)  ·  大小: %s  ·  修改时间: %s",
				label, ext, FormatByteSize(fi.Size()), fi.ModTime().Format("2006-01-02 15:04")),
		}
		if thumb, qerr := extractMacOSQuickLookThumbnail(absPath); qerr == nil && thumb != nil {
			mp.CanvasRows = RenderImageHalfBlock(thumb, canvasCols, canvasRows)
		}
	case MediaAudio:
		mp.MetaLines = append(mp.MetaLines,
			fmt.Sprintf("音频文件 (%s)  ·  大小: %s  ·  修改时间: %s",
				ext, FormatByteSize(fi.Size()), fi.ModTime().Format("2006-01-02 15:04")),
		)
		mp.MetaLines = append(mp.MetaLines, probeAudioMeta(absPath)...)
	}
	return mp, nil
}
