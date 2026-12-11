package voice

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:generate ../../wasm/silk/build.sh
//go:embed voice.wasm
var voiceWASM []byte

type wasmEngine struct {
	rt  wazero.Runtime
	mod wazero.CompiledModule
}

var loadWASMEngine = sync.OnceValues(func() (*wasmEngine, error) {
	ctx := context.Background()
	rt := wazero.NewRuntime(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("init voice WASI runtime: %w", err)
	}
	mod, err := rt.CompileModule(ctx, voiceWASM)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("compile embedded voice module: %w", err)
	}
	return &wasmEngine{rt: rt, mod: mod}, nil
})

func validateNativeSILKFraming(native []byte) error {
	pos := 0
	switch {
	case bytes.HasPrefix(native, NativeVoiceHeader):
		pos = len(NativeVoiceHeader)
	case len(native) > 1 && bytes.HasPrefix(native[1:], NativeVoiceHeader):
		pos = 1 + len(NativeVoiceHeader)
	default:
		return errors.New("missing SILK_V3 header")
	}
	frames := 0
	for pos < len(native) {
		if pos+2 > len(native) {
			return errors.New("truncated SILK frame header")
		}
		n := int(int16(binary.LittleEndian.Uint16(native[pos : pos+2])))
		pos += 2
		if n == -1 {
			break
		}
		if n < 0 {
			return fmt.Errorf("invalid SILK frame length: %d", n)
		}
		if pos+n > len(native) {
			return fmt.Errorf("truncated SILK frame payload: need %d bytes, have %d", n, len(native)-pos)
		}
		if n > 0 {
			frames++
		}
		pos += n
	}
	if frames == 0 {
		return errors.New("native voice stream contains no valid frames")
	}
	return nil
}

// DecodeNativeWAV decodes a native voice payload into a 24 kHz mono 16-bit PCM
// WAV byte slice in memory using the embedded WebAssembly decoder.
func DecodeNativeWAV(native []byte) ([]byte, error) {
	if len(native) == 0 {
		return nil, errors.New("native voice payload is empty")
	}
	if err := validateNativeSILKFraming(native); err != nil {
		return nil, err
	}
	eng, err := loadWASMEngine()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	inst, err := eng.rt.InstantiateModule(ctx, eng.mod, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		return nil, fmt.Errorf("instantiate embedded voice decoder: %w", err)
	}
	defer inst.Close(ctx)

	if initFn := inst.ExportedFunction("_initialize"); initFn != nil {
		if _, err := initFn.Call(ctx); err != nil {
			return nil, fmt.Errorf("initialize embedded voice decoder: %w", err)
		}
	}
	malloc := inst.ExportedFunction("malloc")
	decodeFn := inst.ExportedFunction("tg_voice_decode_wav")
	mem := inst.Memory()
	if malloc == nil || decodeFn == nil || mem == nil {
		return nil, errors.New("embedded voice decoder exports are incomplete")
	}

	// Allocate input buffer plus a 4-byte out_len slot.
	allocSize := uint64(len(native)) + 8
	res, err := malloc.Call(ctx, allocSize)
	if err != nil || len(res) == 0 || res[0] == 0 {
		return nil, errors.New("allocate voice input buffer failed")
	}
	inPtr := uint32(res[0])
	outLenPtr := (inPtr + uint32(len(native)) + 3) &^ 3
	if !mem.Write(inPtr, native) || !mem.WriteUint32Le(outLenPtr, 0) {
		return nil, errors.New("write voice input buffer failed")
	}

	decRes, err := decodeFn.Call(ctx, uint64(inPtr), uint64(len(native)), uint64(SampleRate), uint64(outLenPtr))
	if err != nil {
		return nil, fmt.Errorf("embedded voice decode failed: %w", err)
	}
	if len(decRes) == 0 || uint32(decRes[0]) == 0 {
		return nil, errors.New("native voice stream contains no valid frames")
	}
	outPtr := uint32(decRes[0])
	outLen, ok := mem.ReadUint32Le(outLenPtr)
	if !ok || outLen < wavHeaderLen {
		return nil, errors.New("embedded voice decoder did not produce a complete WAV header")
	}
	raw, ok := mem.Read(outPtr, outLen)
	if !ok {
		return nil, errors.New("embedded voice decoder output exceeded linear memory")
	}
	if string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, errors.New("embedded voice decoder produced an invalid WAV header")
	}
	if binary.LittleEndian.Uint32(raw[24:28]) != SampleRate {
		return nil, errors.New("embedded voice decoder produced unexpected sample rate")
	}
	wav := make([]byte, len(raw))
	copy(wav, raw)
	return wav, nil
}
