// Match the go-sqlite3 ABI and enable the project's SQLCipher codec.
#include "sqlite_opt.h"
#undef SQLITE_THREADSAFE
#define SQLITE_THREADSAFE 2
#define SQLITE_MUTEX_NOOP 1
#undef SQLITE_OMIT_AUTOINIT
#define SQLITE_TEMP_STORE 2
#define SQLITE_HAS_CODEC 1
#define SQLITE_EXTRA_INIT tg_extra_init
#define SQLITE_EXTRA_SHUTDOWN sqlcipher_extra_shutdown
#define SQLCIPHER_CRYPTO_CUSTOM tg_crypto_setup
#define SQLCIPHER_OMIT_LOG
#define SQLCIPHER_OMIT_DEFAULT_LOGGING
#define SQLCIPHER_OMIT_PROFILE
#define OMIT_MEMLOCK
