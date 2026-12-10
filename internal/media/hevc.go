package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"

	"github.com/gen2brain/h265/hevc"
)

const jpegQuality = 92

// decodeHEVCToJPEG decodes the first picture of an Annex B HEVC stream in pure
// Go and encodes it as a JFIF JPEG.
func decodeHEVCToJPEG(stream []byte, threads int) ([]byte, error) {
	nals := hevc.SplitAnnexB(stream)
	if len(nals) == 0 {
		return nil, errors.New("tggf stream contains no HEVC NAL units")
	}
	var dec hevc.Decoder
	dec.Threads(threads)
	dec.FrameThreads(1)

	var first *hevc.Picture
	var firstErr error
	take := func(pics []*hevc.Picture) {
		for _, p := range pics {
			if first == nil && p != nil && p.CropW > 0 && p.CropH > 0 {
				first = p
			} else if p != nil {
				p.Release()
			}
		}
	}
	for _, nal := range nals {
		pics, err := dec.DecodeNAL(nal)
		take(pics)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if first != nil {
			break
		}
	}
	if first == nil {
		take(dec.Flush())
	}
	if first == nil {
		if firstErr != nil {
			return nil, fmt.Errorf("hevc tggf decode failed: %w", firstErr)
		}
		return nil, errors.New("hevc tggf decode produced no picture")
	}
	defer first.Release()

	img, err := pictureToImage(first)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("encode tggf JPEG: %w", err)
	}
	return out.Bytes(), nil
}

func pictureToImage(pic *hevc.Picture) (image.Image, error) {
	w, h := pic.CropW, pic.CropH
	if w <= 0 || h <= 0 {
		return nil, errors.New("hevc picture has empty dimensions")
	}
	rect := image.Rect(0, 0, w, h)
	depthY := max(pic.BitDepth, 8)
	depthC := max(pic.BitDepthC, 8)
	use16 := depthY > 8 || depthC > 8

	var ratio image.YCbCrSubsampleRatio
	sw, sh := 1, 1
	switch pic.ChromaFormat {
	case 0: // monochrome
	case 1:
		ratio, sw, sh = image.YCbCrSubsampleRatio420, 2, 2
	case 2:
		ratio, sw, sh = image.YCbCrSubsampleRatio422, 2, 1
	case 3:
		ratio = image.YCbCrSubsampleRatio444
	default:
		return nil, fmt.Errorf("unsupported HEVC chroma format: %d", pic.ChromaFormat)
	}

	// Zero-copy fast path for 8-bit full-range planes aligned to chroma grid.
	if !use16 && pic.FullRange && pic.CropX%sw == 0 && pic.CropY%sh == 0 {
		yOff := pic.CropY*pic.StrideY + pic.CropX
		if pic.ChromaFormat == 0 {
			return &image.Gray{Pix: pic.Y[yOff:], Stride: pic.StrideY, Rect: rect}, nil
		}
		cOff := (pic.CropY/sh)*pic.StrideC + pic.CropX/sw
		return &image.YCbCr{
			Y: pic.Y[yOff:], Cb: pic.Cb[cOff:], Cr: pic.Cr[cOff:],
			YStride: pic.StrideY, CStride: pic.StrideC, SubsampleRatio: ratio, Rect: rect,
		}, nil
	}

	readPlane := func(p8 []uint8, p16 []uint16, idx int) int {
		if use16 {
			return int(p16[idx])
		}
		return int(p8[idx])
	}
	mapSample := func(v, depth, lowBase, spanBase int) uint8 {
		if pic.FullRange {
			maxV := (1 << depth) - 1
			return clampU8((v*255 + maxV/2) / maxV)
		}
		low := lowBase << (depth - 8)
		span := spanBase << (depth - 8)
		return clampU8(((v-low)*255 + span/2) / span)
	}

	yOut := make([]uint8, w*h)
	for r := range h {
		src := (pic.CropY+r)*pic.StrideY + pic.CropX
		for c := range w {
			yOut[r*w+c] = mapSample(readPlane(pic.Y, pic.Y16, src+c), depthY, 16, 219)
		}
	}
	if pic.ChromaFormat == 0 {
		return &image.Gray{Pix: yOut, Stride: w, Rect: rect}, nil
	}
	cw, ch := (w+sw-1)/sw, (h+sh-1)/sh
	cbOut, crOut := make([]uint8, cw*ch), make([]uint8, cw*ch)
	ux, uy := pic.CropX/sw, pic.CropY/sh
	for r := range ch {
		src := (uy+r)*pic.StrideC + ux
		for c := range cw {
			cbOut[r*cw+c] = mapSample(readPlane(pic.Cb, pic.Cb16, src+c), depthC, 16, 224)
			crOut[r*cw+c] = mapSample(readPlane(pic.Cr, pic.Cr16, src+c), depthC, 16, 224)
		}
	}
	return &image.YCbCr{
		Y: yOut, Cb: cbOut, Cr: crOut,
		YStride: w, CStride: cw, SubsampleRatio: ratio, Rect: rect,
	}, nil
}

func clampU8(v int) uint8 {
	return uint8(min(max(v, 0), 255))
}
