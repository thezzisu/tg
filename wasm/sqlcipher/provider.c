// SQLCipher calls these routines from within one connection's Wasm instance.
#include "bearssl.h"

static int provider_random(void *ctx, void *dst, int n) {
  // go-sqlite3's VFS draws directly from the host's crypto/rand.Reader.
  return go_randomness(NULL, n, dst) == n ? SQLITE_OK : SQLITE_ERROR;
}

static const br_hash_class *provider_hash(int algorithm) {
  switch (algorithm) {
  case SQLCIPHER_HMAC_SHA1: return &br_sha1_vtable;
  case SQLCIPHER_HMAC_SHA256: return &br_sha256_vtable;
  case SQLCIPHER_HMAC_SHA512: return &br_sha512_vtable;
  default: return NULL;
  }
}

static int provider_hash_size(void *ctx, int algorithm) {
  switch (algorithm) {
  case SQLCIPHER_HMAC_SHA1: return br_sha1_SIZE;
  case SQLCIPHER_HMAC_SHA256: return br_sha256_SIZE;
  case SQLCIPHER_HMAC_SHA512: return br_sha512_SIZE;
  default: return 0;
  }
}

static int provider_hmac(void *ctx, int algorithm,
                         const unsigned char *key, int key_size,
                         const unsigned char *in, int size,
                         const unsigned char *in2, int size2,
                         unsigned char *out) {
  const br_hash_class *hash = provider_hash(algorithm);
  if (hash == NULL) return SQLITE_ERROR;
  br_hmac_key_context k;
  br_hmac_context mac;
  br_hmac_key_init(&k, hash, key, key_size);
  br_hmac_init(&mac, &k, 0);
  br_hmac_update(&mac, in, size);
  if (size2) br_hmac_update(&mac, in2, size2);
  br_hmac_out(&mac, out);
  sqlcipher_memset(&k, 0, sizeof(k));
  sqlcipher_memset(&mac, 0, sizeof(mac));
  return SQLITE_OK;
}

static int provider_kdf(void *ctx, int algorithm, const unsigned char *pass,
                        int pass_size, const unsigned char *salt, int salt_size,
                        int rounds, int key_size, unsigned char *out) {
  const br_hash_class *hash = provider_hash(algorithm);
  if (hash == NULL || rounds < 1) return SQLITE_ERROR;
  br_hmac_key_context k;
  br_hmac_context mac;
  unsigned char u[br_sha512_SIZE];
  br_hmac_key_init(&k, hash, pass, pass_size);
  // RFC 8018, section 5.2. Each block uses a big-endian one-based index.
  for (uint32_t block = 1; key_size > 0; block++) {
    unsigned char index[4] = {block >> 24, block >> 16, block >> 8, block};
    br_hmac_init(&mac, &k, 0);
    br_hmac_update(&mac, salt, salt_size);
    br_hmac_update(&mac, index, sizeof(index));
    int digest_size = (int) br_hmac_out(&mac, u);
    int n = key_size < digest_size ? key_size : digest_size;
    memcpy(out, u, n);
    for (int j = 1; j < rounds; j++) {
      br_hmac_init(&mac, &k, 0);
      br_hmac_update(&mac, u, digest_size);
      br_hmac_out(&mac, u);
      for (int i = 0; i < n; i++) out[i] ^= u[i];
    }
    out += n;
    key_size -= n;
  }
  sqlcipher_memset(u, 0, sizeof(u));
  sqlcipher_memset(&mac, 0, sizeof(mac));
  sqlcipher_memset(&k, 0, sizeof(k));
  return SQLITE_OK;
}

static int provider_cipher(void *ctx, int mode, const unsigned char *key,
                           int key_size, const unsigned char *iv,
                           const unsigned char *in, int size, unsigned char *out) {
  if (key_size != 32 || size % 16 != 0) return SQLITE_ERROR;
  unsigned char chain[16];
  memcpy(chain, iv, sizeof(chain));
  memmove(out, in, size);
  if (mode == SQLCIPHER_ENCRYPT) {
    br_aes_ct_cbcenc_keys c;
    br_aes_ct_cbcenc_init(&c, key, key_size);
    br_aes_ct_cbcenc_run(&c, chain, out, size);
    sqlcipher_memset(&c, 0, sizeof(c));
  } else {
    br_aes_ct_cbcdec_keys c;
    br_aes_ct_cbcdec_init(&c, key, key_size);
    br_aes_ct_cbcdec_run(&c, chain, out, size);
    sqlcipher_memset(&c, 0, sizeof(c));
  }
  return SQLITE_OK;
}

static int provider_seed(void *ctx, const void *buf, int n) { return SQLITE_OK; }
static const char *provider_name(void *ctx) { return "BearSSL"; }
static const char *provider_version(void *ctx) { return "0.6"; }
static const char *provider_cipher_name(void *ctx) { return "AES-256-CBC"; }
static int provider_key_size(void *ctx) { return 32; }
static int provider_block_size(void *ctx) { return 16; }
static int provider_context(void **ctx) { return SQLITE_OK; }
static int provider_fips(void *ctx) { return 0; }

int tg_crypto_setup(sqlcipher_provider *p) {
  *p = (sqlcipher_provider){
    .get_provider_name = provider_name, .get_provider_version = provider_version,
    .random = provider_random, .add_random = provider_seed,
    .hmac = provider_hmac, .kdf = provider_kdf, .cipher = provider_cipher,
    .get_cipher = provider_cipher_name, .get_key_sz = provider_key_size,
    .get_iv_sz = provider_block_size, .get_block_sz = provider_block_size,
    .get_hmac_sz = provider_hash_size, .fips_status = provider_fips,
    .ctx_init = provider_context, .ctx_free = provider_context,
  };
  return SQLITE_OK;
}
