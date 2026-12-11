package voice

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/thezzisu/tg/v2/internal/env"
)

func nativeFixture() []byte { return append(slices.Clone(NativeVoiceHeader), " payload"...) }

// validNativeToneHex is a real 40 ms (2 x 20 ms packets, 960 samples @ 24 kHz)
// 440 Hz sine wave encoded as a native voice stream with the 0x02 pad prefix.
const validNativeToneHex = "02232153494c4b5f5633" +
	"2600cb5ac39a3a77c6c7570aa198f14aa4aa45d38f634fbd214ef1d090d32d63df366aef8582a09f" +
	"3400c19fe5949199de6e13569118ded15c6cc955bbf1366d50c58fa2c0ae99de318a1bda86dde90afc9a45918e79570e3f20b19d33cf"

func validNativeTone(t *testing.T) []byte {
	t.Helper()
	b, err := hex.DecodeString(validNativeToneHex)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSniff(t *testing.T) {
	native := nativeFixture()
	cases := []struct {
		name   string
		data   []byte
		bytes  []byte
		format Format
	}{
		{"native", native, native, NativeEncoded},
		{"native with pad byte", append([]byte{2}, native...), native, NativeEncoded},
		{"two pad bytes is raw", append([]byte{2, 2}, native...), append([]byte{2, 2}, native...), Raw},
		{"amr", []byte("#!AMR\nxx"), []byte("#!AMR\nxx"), Amr},
		{"raw", []byte{1}, []byte{1}, Raw},
		{"header only", NativeVoiceHeader, NativeVoiceHeader, NativeEncoded},
	}
	for _, c := range cases {
		p, ok := Sniff(c.data)
		if !ok || p.Format != c.format || !bytes.Equal(p.Bytes, c.bytes) {
			t.Errorf("%s: got %+v, %v", c.name, p, ok)
		}
	}
	if _, ok := Sniff(nil); ok {
		t.Error("empty blob sniffed")
	}
	if NativeEncoded.Ext() != "silk" || Amr.Ext() != "amr" || Raw.Ext() != "aud" {
		t.Error("extensions changed")
	}
}

func TestBuiltInDecodeWAV(t *testing.T) {
	raw := validNativeTone(t)
	// Verify both the raw 0x02-prefixed stream and the unpadded payload Sniff returns.
	snipped, ok := Sniff(raw)
	if !ok || snipped.Format != NativeEncoded {
		t.Fatalf("Sniff failed: %+v, %v", snipped, ok)
	}
	for _, input := range [][]byte{raw, snipped.Bytes} {
		wav, err := DecodeNativeWAV(input)
		if err != nil {
			t.Fatalf("DecodeNativeWAV failed: %v", err)
		}
		// 44-byte WAV header + 960 samples * 2 bytes = 1964 bytes.
		const wantPCMBytes = 960 * 2
		if len(wav) != wavHeaderLen+wantPCMBytes {
			t.Fatalf("WAV len = %d, want %d", len(wav), wavHeaderLen+wantPCMBytes)
		}
		if string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
			t.Fatalf("unexpected WAV chunk headers: %q", wav[:44])
		}
		if gotRate := binary.LittleEndian.Uint32(wav[24:28]); gotRate != SampleRate {
			t.Fatalf("sample rate = %d, want %d", gotRate, SampleRate)
		}
		if gotDataLen := binary.LittleEndian.Uint32(wav[40:44]); gotDataLen != wantPCMBytes {
			t.Fatalf("data chunk size = %d, want %d", gotDataLen, wantPCMBytes)
		}
		nonZero := false
		for i := wavHeaderLen; i+1 < len(wav); i += 2 {
			if int16(binary.LittleEndian.Uint16(wav[i:i+2])) != 0 {
				nonZero = true
				break
			}
		}
		if !nonZero {
			t.Fatal("decoded WAV PCM is all silence")
		}
	}

	// Export through the default built-in decoder writes .wav without external tools.
	d, err := ResolveDecoder(env.Env{})
	if err != nil || !d.BuiltIn || d.Label() != "built-in" {
		t.Fatalf("ResolveDecoder default = %+v, %v", d, err)
	}
	out := t.TempDir()
	res, err := Export(snipped, &d, func(ext string) string { return filepath.Join(out, "tone."+ext) })
	if err != nil || res.Outcome != WAV || filepath.Ext(res.Path) != ".wav" {
		t.Fatalf("built-in Export = %+v, %v", res, err)
	}

	// Corrupt/non-frame bytes after the magic fail cleanly and fall back to .silk.
	corrupt, _ := Sniff(nativeFixture())
	res2, err := Export(corrupt, &d, func(ext string) string { return filepath.Join(out, "bad."+ext) })
	if err != nil || res2.Outcome != Native || filepath.Ext(res2.Path) != ".silk" || res2.Reason == nil {
		t.Fatalf("corrupt fallback Export = %+v, %v", res2, err)
	}
}

// fakeDecoder writes an executable shell script standing in for an external override decoder.
func fakeDecoder(t *testing.T, body string) *Decoder {
	if runtime.GOOS == "windows" {
		t.Skip("fake decoder uses /bin/sh")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "fake-voice-decoder")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Decoder{Path: p, TempDir: dir}
}

// Scripts parse -o like the external decoder and check the protocol.
const (
	parseArgs = `[ "$1" = decode ] || exit 2
out=''; wav=0; rate=''; tolerant=''; in=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    -i) shift; in="$1" ;;
    -o) shift; out="$1" ;;
    --sample-rate) shift; rate="$1" ;;
    --tolerant) shift; tolerant="$1" ;;
    --wav) wav=1 ;;
  esac
  shift
done
[ "$wav" = 1 ] && [ "$rate" = 24000 ] && [ "$tolerant" = skip ] || exit 3
case "$in" in *.silk) ;; *) exit 4 ;; esac
`
	goodWAV = `printf 'RIFF....WAVE................................' > "$out"
`
)

func TestExport(t *testing.T) {
	native, _ := Sniff(nativeFixture())
	cases := []struct {
		name    string
		decoder string // "" for no decoder
		outcome Outcome
		ext     string
	}{
		{"decoded", parseArgs + goodWAV, WAV, "wav"},
		{"decoder fails after partial output", parseArgs + "printf partial > \"$out\"\nexit 1\n", Native, "silk"},
		{"decoder writes nothing", "exit 0\n", Native, "silk"},
		{"decoder writes an invalid header", parseArgs + "printf 'not a wav file' > \"$out\"\n", Native, "silk"},
		{"short header", parseArgs + "printf 'RIFF....WAVE' > \"$out\"\n", Native, "silk"},
		{"no decoder", "", Native, "silk"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			pathFor := func(ext string) string { return filepath.Join(out, "v_Voice_34_0001_7."+ext) }
			var d *Decoder
			if c.decoder != "" {
				d = fakeDecoder(t, c.decoder)
				// A stale WAV from an earlier export must not survive a
				// failed decode.
				os.WriteFile(pathFor("wav"), []byte("RIFF....WAVE................................"), 0o644)
			}
			res, err := Export(native, d, pathFor)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != c.outcome || res.Path != pathFor(c.ext) || res.Format != NativeEncoded {
				t.Fatalf("got %+v", res)
			}
			if (res.Outcome == Native) != (res.Reason != nil) {
				t.Fatalf("reason = %v", res.Reason)
			}
			if c.decoder == "" && !errors.Is(res.Reason, ErrNoDecoder) {
				t.Fatalf("reason = %v", res.Reason)
			}
			entries, _ := os.ReadDir(out)
			if len(entries) != 1 {
				t.Fatalf("output files = %v", entries)
			}
			if res.Outcome == Native {
				if got, _ := os.ReadFile(res.Path); !bytes.Equal(got, native.Bytes) {
					t.Fatalf("native file = %q", got)
				}
			}
		})
	}
}

func TestExportPassthrough(t *testing.T) {
	out := t.TempDir()
	p, _ := Sniff([]byte("#!AMR\nxx"))
	res, err := Export(p, fakeDecoder(t, "exit 9\n"), func(ext string) string { return filepath.Join(out, "a."+ext) })
	if err != nil || res.Outcome != Passthrough || res.Path != filepath.Join(out, "a.amr") || res.Reason != nil {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestTruncatedSecondSILKFrameFallsBackInsteadOfPartialWAV(t *testing.T) {
	full := validNativeTone(t)
	// Cut 6 bytes off the end of frame 2 while keeping frame 1 completely valid.
	truncated := full[:len(full)-6]
	if _, err := DecodeNativeWAV(truncated); err == nil {
		t.Fatal("DecodeNativeWAV accepted truncated second SILK frame")
	}
	snipped, ok := Sniff(truncated)
	if !ok || snipped.Format != NativeEncoded {
		t.Fatalf("Sniff(truncated) = %+v, %v", snipped, ok)
	}
	d := BuiltInDecoder()
	out := t.TempDir()
	res, err := Export(snipped, &d, func(ext string) string { return filepath.Join(out, "trunc."+ext) })
	if err != nil || res.Outcome != Native || filepath.Ext(res.Path) != ".silk" {
		t.Fatalf("Export(truncated SILK) = %+v, %v; want Native .silk fallback", res, err)
	}
}
