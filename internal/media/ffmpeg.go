package media

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/par"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// BuiltInHEVCDecoder selects the pure-Go embedded HEVC decoder so wxgf image
// conversion requires no external ffmpeg installation.
const BuiltInHEVCDecoder = "built-in"

// ResolveHEVCDecoder returns the built-in pure-Go HEVC decoder by default, or
// the explicit $TG_FFMPEG executable path when set.
func ResolveHEVCDecoder(e env.Env) string {
	if p := strings.TrimSpace(e.Var("TG_FFMPEG")); p != "" {
		return p
	}
	return BuiltInHEVCDecoder
}

// FFmpegPath returns the active HEVC decoder identifier (`built-in` by default,
// or $TG_FFMPEG when overridden). It never fails because tg embeds a pure-Go
// HEVC decoder.
func FFmpegPath(e env.Env) (string, error) {
	return ResolveHEVCDecoder(e), nil
}

// jpegOutputArgs are shared by single and batched external ffmpeg conversions.
var jpegOutputArgs = []string{"-frames:v", "1", "-f", "image2pipe", "-vcodec", "mjpeg"}

// HEVCToJPEG converts one HEVC picture to JPEG using the built-in pure-Go
// decoder (when ffmpeg is "" or BuiltInHEVCDecoder) or an external ffmpeg path.
func HEVCToJPEG(ffmpeg string, hevc []byte) ([]byte, error) {
	if ffmpeg == "" || ffmpeg == BuiltInHEVCDecoder {
		return decodeHEVCToJPEG(hevc, 0)
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "hevc", "-i", "pipe:0"}
	args = append(append(args, jpegOutputArgs...), "pipe:1")
	cmd := exec.Command(ffmpeg, args...)
	cmd.Stdin = bytes.NewReader(hevc)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("start ffmpeg (%s) for wxgf: %w", ffmpeg, err)
		}
		return nil, fmt.Errorf("ffmpeg wxgf decode failed: %s", strings.TrimSpace(stderr.String()))
	}
	if DetectExt(stdout.Bytes()) != "jpg" {
		return nil, errors.New("ffmpeg wxgf output is not JPEG")
	}
	return stdout.Bytes(), nil
}

// HEVCBatchToJPEG converts several HEVC pictures to JPEG. With the built-in
// decoder it runs directly in memory; with an external ffmpeg override it
// batches conversion into a single ffmpeg process.
func HEVCBatchToJPEG(ffmpeg string, hevcs [][]byte) ([][]byte, error) {
	if ffmpeg == "" || ffmpeg == BuiltInHEVCDecoder {
		out := make([][]byte, len(hevcs))
		for i, h := range hevcs {
			jpg, err := decodeHEVCToJPEG(h, 1)
			if err != nil {
				return nil, err
			}
			out[i] = jpg
		}
		return out, nil
	}

	// The 0700 directory holds plaintext only until it is removed.
	dir, err := paths.CreatePrivateTempDir(os.TempDir(), "tg-hevc-")
	if err != nil {
		return nil, fmt.Errorf("create temporary HEVC dir: %w", err)
	}
	defer os.RemoveAll(dir)

	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	for i, hevc := range hevcs {
		input := filepath.Join(dir, strconv.Itoa(i)+".hevc")
		if err := os.WriteFile(input, hevc, 0o600); err != nil {
			return nil, fmt.Errorf("write temporary HEVC: %w", err)
		}
		args = append(args, "-nofind_stream_info", "-f", "hevc", "-i", input)
	}
	outputs := make([]string, len(hevcs))
	for i := range hevcs {
		outputs[i] = filepath.Join(dir, strconv.Itoa(i)+".jpg")
		args = append(args, "-map", strconv.Itoa(i)+":v")
		args = append(append(args, jpegOutputArgs...), outputs[i])
	}
	cmd := exec.Command(ffmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("start ffmpeg (%s) for wxgf: %w", ffmpeg, err)
		}
		return nil, fmt.Errorf("ffmpeg wxgf batch failed: %s", strings.TrimSpace(stderr.String()))
	}
	jpgs := make([][]byte, len(outputs))
	for i, p := range outputs {
		jpg, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read ffmpeg batch output: %w", err)
		}
		if DetectExt(jpg) != "jpg" {
			return nil, errors.New("ffmpeg wxgf output is not JPEG")
		}
		jpgs[i] = jpg
	}
	return jpgs, nil
}

// JPEGBatchSize is images per external ffmpeg process.
const JPEGBatchSize = 16

// JPEGResult is one converted picture or why it failed.
type JPEGResult struct {
	JPEG []byte
	Err  error
}

// HEVCsToJPEG converts many pictures in parallel across up to jobs workers.
// Results are in input order.
func HEVCsToJPEG(ffmpeg string, hevcs [][]byte, jobs int) []JPEGResult {
	if ffmpeg == "" || ffmpeg == BuiltInHEVCDecoder {
		return par.Map(hevcs, jobs, func(h []byte) JPEGResult {
			jpg, err := decodeHEVCToJPEG(h, 1)
			return JPEGResult{JPEG: jpg, Err: err}
		})
	}

	var batches [][][]byte
	for start := 0; start < len(hevcs); start += JPEGBatchSize {
		batches = append(batches, hevcs[start:min(start+JPEGBatchSize, len(hevcs))])
	}
	converted := par.Map(batches, jobs, func(batch [][]byte) []JPEGResult {
		out := make([]JPEGResult, len(batch))
		if jpgs, err := HEVCBatchToJPEG(ffmpeg, batch); err == nil {
			for i, jpg := range jpgs {
				out[i].JPEG = jpg
			}
			return out
		}
		for i, hevc := range batch {
			out[i].JPEG, out[i].Err = HEVCToJPEG(ffmpeg, hevc)
		}
		return out
	})
	results := make([]JPEGResult, 0, len(hevcs))
	for _, batch := range converted {
		results = append(results, batch...)
	}
	return results
}

// WXGFToJPEG converts a WXGF container to JPEG.
func WXGFToJPEG(ffmpeg string, data []byte) ([]byte, error) {
	hevc, err := WXGFPartition(data)
	if err != nil {
		return nil, err
	}
	return HEVCToJPEG(ffmpeg, hevc)
}
