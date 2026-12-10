#include "sqlite3.c"
#include "func.c"
#include "hooks.c"
#include "pointer.c"
#include "stmt.c"
#include "text.c"
#include "time.c"
#include "vfs.c"
#include "vtab.c"

#include "provider.c"
#include "tokenizer.c"

static void register_tokenizer(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
  int rc = tg_register_tokenizer(sqlite3_context_db_handle(ctx));
  if (rc != SQLITE_OK) sqlite3_result_error_code(ctx, rc);
}

static void configure_key(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
  int rc = sqlite3_key(sqlite3_context_db_handle(ctx),
                       sqlite3_value_blob(argv[0]), sqlite3_value_bytes(argv[0]));
  if (rc != SQLITE_OK) sqlite3_result_error_code(ctx, rc);
}

static int register_helpers(sqlite3 *db, char **err, const sqlite3_api_routines *api) {
  int flags = SQLITE_UTF8 | SQLITE_DIRECTONLY;
  int rc = sqlite3_create_function(db, "tg_key", 1, flags, NULL, configure_key, NULL, NULL);
  if (rc != SQLITE_OK) return rc;
  return sqlite3_create_function(db, "tg_register_tokenizer", 0, flags, NULL,
                                 register_tokenizer, NULL, NULL);
}

// Autoinit runs for each instance at runtime, so SQLCipher obtains fresh entropy.
int tg_extra_init(const char *arg) {
  int rc = sqlcipher_extra_init(arg);
  if (rc != SQLITE_OK) return rc;
  return sqlite3_auto_extension((void (*)(void))register_helpers);
}
