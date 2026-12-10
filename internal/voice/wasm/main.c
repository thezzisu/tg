#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    int32_t api_sample_rate;
    int32_t frame_size;
    int32_t frames_per_packet;
    int32_t more_internal_decoder_frames;
    int32_t in_band_fec_offset;
} dec_control_t;

extern int32_t CODEC_GET_SIZE(int32_t *dec_size_bytes);
extern int32_t CODEC_INIT(void *dec_state);
extern int32_t CODEC_DECODE(
    void *dec_state,
    dec_control_t *dec_control,
    int32_t lost_flag,
    const uint8_t *in_data,
    const int32_t n_bytes,
    int16_t *samples_out,
    int16_t *n_samples_out
);

static const uint8_t voice_magic[9] = {
    0x23, 0x21, 0x53, 0x49, 0x4c, 0x4b, 0x5f, 0x56, 0x33
};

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
    if (in == NULL || out_len_ptr == NULL || in_len < sizeof(voice_magic)) {
        return NULL;
    }

    uint32_t pos = 0;
    if (memcmp(in, voice_magic, sizeof(voice_magic)) == 0) {
        pos = sizeof(voice_magic);
    } else if (in_len >= 1 + sizeof(voice_magic) &&
               memcmp(in + 1, voice_magic, sizeof(voice_magic)) == 0) {
        pos = 1 + sizeof(voice_magic);
    } else {
        return NULL;
    }

    if (sample_rate != 8000 && sample_rate != 12000 && sample_rate != 16000 &&
        sample_rate != 24000 && sample_rate != 48000) {
        sample_rate = 24000;
    }

    int32_t dec_bytes = 0;
    if (CODEC_GET_SIZE(&dec_bytes) != 0 || dec_bytes <= 0) {
        return NULL;
    }
    void *dec = malloc((size_t)dec_bytes);
    if (dec == NULL) {
        return NULL;
    }
    if (CODEC_INIT(dec) != 0) {
        free(dec);
        return NULL;
    }

    dec_control_t ctrl;
    memset(&ctrl, 0, sizeof(ctrl));
    ctrl.api_sample_rate = (int32_t)sample_rate;
    ctrl.frames_per_packet = 1;

    size_t cap = WAV_HEADER_LEN + (size_t)in_len * 32u;
    if (cap < 4096u) {
        cap = 4096u;
    }
    uint8_t *out = (uint8_t *)malloc(cap);
    if (out == NULL) {
        free(dec);
        return NULL;
    }

    size_t pcm_bytes = 0;
    int16_t frame_samples[MAX_FRAME_SAMPLES];

    while (pos + 2u <= in_len) {
        uint16_t raw_len = (uint16_t)in[pos] | ((uint16_t)in[pos + 1u] << 8);
        int16_t pkt_len = (int16_t)raw_len;
        pos += 2u;

        if (pkt_len < 0) {
            break;
        }
        if (pkt_len == 0) {
            continue;
        }
        if ((uint32_t)pkt_len > in_len - pos) {
            break;
        }

        const uint8_t *pkt = in + pos;
        pos += (uint32_t)pkt_len;

        int frames = 0;
        do {
            int16_t n_samples = 0;
            int32_t ret = CODEC_DECODE(
                dec, &ctrl, 0, pkt, (int32_t)pkt_len, frame_samples, &n_samples
            );
            if (ret != 0 || n_samples <= 0) {
                break;
            }
            size_t chunk_bytes = (size_t)n_samples * sizeof(int16_t);
            if (WAV_HEADER_LEN + pcm_bytes + chunk_bytes > cap) {
                size_t next_cap = cap * 2u;
                while (next_cap < WAV_HEADER_LEN + pcm_bytes + chunk_bytes) {
                    if (next_cap > (size_t)0x7fffffffu / 2u) {
                        free(out);
                        free(dec);
                        return NULL;
                    }
                    next_cap *= 2u;
                }
                uint8_t *grown = (uint8_t *)realloc(out, next_cap);
                if (grown == NULL) {
                    free(out);
                    free(dec);
                    return NULL;
                }
                out = grown;
                cap = next_cap;
            }
            memcpy(out + WAV_HEADER_LEN + pcm_bytes, frame_samples, chunk_bytes);
            pcm_bytes += chunk_bytes;
            frames++;
            if (frames >= MAX_INPUT_FRAMES) {
                break;
            }
        } while (ctrl.more_internal_decoder_frames != 0);
    }

    free(dec);

    if (pcm_bytes == 0 || pcm_bytes > 0xffffffffu - WAV_HEADER_LEN) {
        free(out);
        return NULL;
    }

    uint32_t total_pcm = (uint32_t)pcm_bytes;
    memcpy(out + 0, "RIFF", 4);
    put_u32_le(out + 4, 36u + total_pcm);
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
    put_u32_le(out + 40, total_pcm);

    *out_len_ptr = WAV_HEADER_LEN + total_pcm;
    return out;
}
