#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "SKP_Silk_SDK_API.h"

static const char silk_magic[9] = "#!SILK_V3";

static void put_u16_le(uint8_t *dst, uint16_t v) {
    dst[0] = (uint8_t)(v & 0xffu);
    dst[1] = (uint8_t)((v >> 8) & 0xffu);
}

static void put_u32_le(uint8_t *dst, uint32_t v) {
    dst[0] = (uint8_t)(v & 0xffu);
    dst[1] = (uint8_t)((v >> 8) & 0xffu);
    dst[2] = (uint8_t)((v >> 16) & 0xffu);
    dst[3] = (uint8_t)((v >> 24) & 0xffu);
}

enum {
    WAV_HEADER_LEN    = 44,
    MAX_INPUT_FRAMES  = 5,
    FRAME_LENGTH_MS   = 20,
    MAX_API_FS_KHZ    = 48,
    MAX_FRAME_SAMPLES = FRAME_LENGTH_MS * MAX_API_FS_KHZ * 2
};

__attribute__((export_name("tg_voice_decode_wav")))
uint8_t *tg_voice_decode_wav(
    const uint8_t *in,
    uint32_t in_len,
    uint32_t sample_rate,
    uint32_t *out_len_ptr
) {
    if (out_len_ptr != NULL) {
        *out_len_ptr = 0;
    }
    if (in == NULL || out_len_ptr == NULL || in_len < sizeof(silk_magic)) {
        return NULL;
    }

    uint32_t pos = 0;
    if (memcmp(in, silk_magic, sizeof(silk_magic)) == 0) {
        pos = sizeof(silk_magic);
    } else if (in_len >= 1 + sizeof(silk_magic) &&
               memcmp(in + 1, silk_magic, sizeof(silk_magic)) == 0) {
        pos = 1 + sizeof(silk_magic);
    } else {
        return NULL;
    }

    if (sample_rate != 8000 && sample_rate != 12000 && sample_rate != 16000 &&
        sample_rate != 24000 && sample_rate != 48000) {
        sample_rate = 24000;
    }

    SKP_int32 dec_bytes = 0;
    if (SKP_Silk_SDK_Get_Decoder_Size(&dec_bytes) != 0 || dec_bytes <= 0) {
        return NULL;
    }
    void *dec = malloc((size_t)dec_bytes);
    if (dec == NULL) {
        return NULL;
    }
    if (SKP_Silk_SDK_InitDecoder(dec) != 0) {
        free(dec);
        return NULL;
    }

    SKP_SILK_SDK_DecControlStruct ctrl;
    memset(&ctrl, 0, sizeof(ctrl));
    ctrl.API_sampleRate = (SKP_int32)sample_rate;
    ctrl.framesPerPacket = 1;

    size_t pcm_cap = 65536;
    size_t pcm_bytes = 0;
    uint8_t *out = (uint8_t *)malloc(WAV_HEADER_LEN + pcm_cap);
    if (out == NULL) {
        free(dec);
        return NULL;
    }

    int16_t frame_samples[MAX_FRAME_SAMPLES * MAX_INPUT_FRAMES];
    while (pos + 2 <= in_len) {
        int16_t n_bytes = (int16_t)((uint16_t)in[pos] | ((uint16_t)in[pos + 1] << 8));
        pos += 2;
        if (n_bytes < 0) {
            break;
        }
        if (n_bytes == 0) {
            continue;
        }
        if ((uint32_t)n_bytes > in_len - pos) {
            break;
        }
        const uint8_t *payload = in + pos;
        pos += (uint32_t)n_bytes;

        int frames = 0;
        do {
            SKP_int16 n_samples = 0;
            if (SKP_Silk_SDK_Decode(dec, &ctrl, 0, payload, (SKP_int)n_bytes, frame_samples, &n_samples) != 0) {
                ctrl.moreInternalDecoderFrames = 0;
                break;
            }
            if (n_samples > 0) {
                size_t chunk_bytes = (size_t)n_samples * sizeof(int16_t);
                if (pcm_bytes + chunk_bytes > pcm_cap) {
                    size_t next_cap = pcm_cap * 2;
                    while (next_cap < pcm_bytes + chunk_bytes) {
                        next_cap *= 2;
                    }
                    uint8_t *grown = (uint8_t *)realloc(out, WAV_HEADER_LEN + next_cap);
                    if (grown == NULL) {
                        free(out);
                        free(dec);
                        return NULL;
                    }
                    out = grown;
                    pcm_cap = next_cap;
                }
                memcpy(out + WAV_HEADER_LEN + pcm_bytes, frame_samples, chunk_bytes);
                pcm_bytes += chunk_bytes;
            }
            frames++;
        } while (ctrl.moreInternalDecoderFrames != 0 && frames < MAX_INPUT_FRAMES);
    }

    free(dec);
    if (pcm_bytes == 0 || pcm_bytes > 0x7fffffffU) {
        free(out);
        return NULL;
    }

    uint32_t data_len = (uint32_t)pcm_bytes;
    uint32_t riff_len = 36u + data_len;
    memcpy(out + 0, "RIFF", 4);
    put_u32_le(out + 4, riff_len);
    memcpy(out + 8, "WAVE", 4);
    memcpy(out + 12, "fmt ", 4);
    put_u32_le(out + 16, 16u);
    put_u16_le(out + 20, 1u);
    put_u16_le(out + 22, 1u);
    put_u32_le(out + 24, sample_rate);
    put_u32_le(out + 28, sample_rate * 2u);
    put_u16_le(out + 32, 2u);
    put_u16_le(out + 34, 16u);
    memcpy(out + 36, "data", 4);
    put_u32_le(out + 40, data_len);

    *out_len_ptr = WAV_HEADER_LEN + data_len;
    return out;
}
