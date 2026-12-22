// nanogopy runtime: declarations shared by C and Go.
#ifndef NGP_H
#define NGP_H
#include <stddef.h>
#include <stdint.h>

// Result status of a Go call.
enum { NGP_OK, NGP_ERROR, NGP_PANIC, NGP_PYEXC, NGP_TYPEERR, NGP_STOP };

// One C->Go call. `in` holds encoded arguments, `out` receives the reply.
typedef struct {
  uint8_t *in;
  uint8_t *out;
  uint64_t out_cap;
  void *exc;       // NGP_PYEXC: borrowed exception, kept alive by `hold`
  uint64_t hold;   // Go handle to drop once the reply is consumed, or 0
  int32_t status;
  int32_t errcls;  // NGP_ERROR: index of a sentinel error, or -1
} ngp_frame;

// Reply of a Go->Python callback. Release with ngp_ret_free.
typedef struct {
  uint8_t *buf;
  void *kept;
  void *exc;       // owned reference, NULL on success
  char *msg;
  int32_t nkept;
  int32_t failed;
} ngp_ret;

void *ngp_alloc(size_t n);
void ngp_callback(void *fn, int32_t cb, const uint8_t *in, ngp_ret *r);
void ngp_ret_free(ngp_ret *r);
void ngp_defer_decref(void *obj);
void *ngp_check_signals(void);
#endif
