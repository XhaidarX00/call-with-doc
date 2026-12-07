package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"unicode"

	"github.com/gen2brain/go-fitz"
)

type PageRoute string

const (
	RouteFastText PageRoute = "fast_text"
	RouteVision   PageRoute = "vision"
)

// TriagedPage holds either extracted clean text or rendered image bytes for a single page.
type TriagedPage struct {
	PageNumber int
	Route      PageRoute
	RawText    string
	ImageBytes []byte
	ImageMIME  string
}

// TriagePDF inspects every page of a PDF independently using a single fitz.Document
// instance (never shared across goroutines) and routes text-only pages vs visual/scan pages.
func TriagePDF(pdfBytes []byte, maxPages int) ([]TriagedPage, error) {
	doc, err := fitz.NewFromMemory(pdfBytes)
	if err != nil {
		return nil, fmt.Errorf("gagal membuka PDF: %w", err)
	}
	defer doc.Close()

	numPages := doc.NumPage()
	if numPages <= 0 {
		return nil, fmt.Errorf("PDF tidak memiliki halaman")
	}
	if maxPages > 0 && numPages > maxPages {
		return nil, fmt.Errorf("jumlah halaman PDF (%d) melebihi batas maksimal (%d halaman)", numPages, maxPages)
	}

	pages := make([]TriagedPage, 0, numPages)
	for i := 0; i < numPages; i++ {
		pageNum := i + 1
		txt, err := doc.Text(i)
		if err != nil {
			txt = ""
		}
		htmlStr, _ := doc.HTML(i, true)
		hasImages := strings.Contains(strings.ToLower(htmlStr), "<img")

		cleanTxt := normalizeExtractedText(txt)
		alnumCount, printableRatio := textQualityStats(cleanTxt)

		// Route to Fast Text only if the page has plenty of valid text AND no embedded images.
		// Pages with diagrams, fraction illustrations, or scanned content go to Vision Path.
		if alnumCount >= 150 && printableRatio >= 0.72 && !hasImages {
			pages = append(pages, TriagedPage{
				PageNumber: pageNum,
				Route:      RouteFastText,
				RawText:    cleanTxt,
			})
			continue
		}

		dpi := computeSafeDPI(doc, i, 1600, 150.0)
		img, err := doc.ImageDPI(i, dpi)
		if err != nil {
			// Fallback to text if render failed unexpectedly and text exists.
			if alnumCount > 20 {
				pages = append(pages, TriagedPage{
					PageNumber: pageNum,
					Route:      RouteFastText,
					RawText:    cleanTxt,
				})
				continue
			}
			return nil, fmt.Errorf("gagal render halaman %d: %w", pageNum, err)
		}

		if isBlankPage(img) && alnumCount < 10 {
			continue
		}

		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
			return nil, fmt.Errorf("gagal encode gambar halaman %d: %w", pageNum, err)
		}

		pages = append(pages, TriagedPage{
			PageNumber: pageNum,
			Route:      RouteVision,
			RawText:    cleanTxt, // optional hint for hybrid pages
			ImageBytes: buf.Bytes(),
			ImageMIME:  "image/jpeg",
		})
	}

	if len(pages) == 0 {
		return nil, fmt.Errorf("tidak ada konten yang terbaca di dalam PDF")
	}
	return pages, nil
}

// PrepareStandaloneImage normalizes EXIF rotation (for JPEG) and packages an uploaded image.
func PrepareStandaloneImage(imgBytes []byte, mimeType string) (TriagedPage, error) {
	if mimeType == "image/jpeg" {
		if rotated, err := autoOrientJPEG(imgBytes); err == nil && len(rotated) > 0 {
			imgBytes = rotated
		}
	}
	return TriagedPage{
		PageNumber: 1,
		Route:      RouteVision,
		ImageBytes: imgBytes,
		ImageMIME:  mimeType,
	}, nil
}

func computeSafeDPI(doc *fitz.Document, pageIdx int, maxSidePx int, targetDPI float64) float64 {
	bounds, err := doc.Bound(pageIdx)
	if err != nil {
		return targetDPI
	}
	w := bounds.Dx()
	h := bounds.Dy()
	maxDimPt := w
	if h > maxDimPt {
		maxDimPt = h
	}
	if maxDimPt <= 0 {
		return targetDPI
	}
	maxDPI := float64(maxSidePx) * 72.0 / float64(maxDimPt)
	dpi := math.Min(targetDPI, maxDPI)
	if dpi < 72.0 {
		dpi = 72.0
	}
	return dpi
}

func isBlankPage(img *image.RGBA) bool {
	if img == nil {
		return true
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return true
	}
	stepX := maxInt(1, w/40)
	stepY := maxInt(1, h/40)
	nonWhite := 0
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			c := img.RGBAAt(x, y)
			if c.R < 245 || c.G < 245 || c.B < 245 {
				nonWhite++
				if nonWhite >= 12 {
					return false
				}
			}
		}
	}
	return true
}

func normalizeExtractedText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func textQualityStats(s string) (alnum int, printableRatio float64) {
	total := 0
	printable := 0
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		total++
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			alnum++
			printable++
		} else if r != unicode.ReplacementChar && unicode.IsPrint(r) {
			printable++
		}
	}
	if total == 0 {
		return 0, 0
	}
	return alnum, float64(printable) / float64(total)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// autoOrientJPEG reads EXIF orientation tag (0x0112) and physically rotates/flips if needed.
func autoOrientJPEG(data []byte) ([]byte, error) {
	orient := readJPEGExifOrientation(data)
	if orient <= 1 || orient > 8 {
		return data, nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, err
	}
	transformed := applyExifOrientation(img, orient)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, transformed, &jpeg.Options{Quality: 90}); err != nil {
		return data, err
	}
	return out.Bytes(), nil
}

func readJPEGExifOrientation(data []byte) int {
	if len(data) < 12 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 < len(data) {
		if data[pos] != 0xFF {
			return 1
		}
		marker := data[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(data) {
			return 1
		}
		if marker == 0xE1 && segLen > 14 && string(data[pos+4:pos+10]) == "Exif\x00\x00" {
			tiff := data[pos+10 : pos+2+segLen]
			return parseTIFFOrientation(tiff)
		}
		pos += 2 + segLen
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 0 || ifdOff+2 > len(tiff) {
		return 1
	}
	entries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	for i := 0; i < entries; i++ {
		off := ifdOff + 2 + i*12
		if off+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[off : off+2])
		if tag == 0x0112 {
			return int(bo.Uint16(tiff[off+8 : off+10]))
		}
	}
	return 1
}

func applyExifOrientation(src image.Image, orient int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.RGBA
	switch orient {
	case 6: // 90 CW
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 3: // 180
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 8: // 270 CW
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	default:
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	}
	return dst
}
