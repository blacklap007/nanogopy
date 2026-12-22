// nanogopy runtime: declarations shared by C and Go.
#ifndef NGP_H
#define NGP_H
#include <stddef.h>
#include <stdint.h>

// Result status of a Go call.
enum { NGP_OK, NGP_ERROR, NGP_PANIC, NGP_PYEXC, NGP_TYPEERR, NGP_STOP, NGP_VALUEERR };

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
enum { NGP_NOTEXIST = 1, NGP_EXIST, NGP_PERMISSION, NGP_TIMEOUT, NGP_CANCELED };
typedef struct {
  uint8_t *buf;
  void *kept;
  void *exc;       // owned reference, NULL on success
  char *msg;
  int32_t nkept;
  int32_t failed;   // 2: shutting down, and not called on behalf of Python
                    // 3: a coroutine was started; ngp_deliver gets its result
  int32_t errcls;   // exc is an instance of this sentinel's class, or -1
  int32_t builtin;  // exc is one of these standard exceptions, or 0
  uint64_t wait;    // failed == 3: identifies the coroutine
} ngp_ret;

// The Python objects that only Go keeps alive; see ngp_gc_run.
typedef struct {
  int64_t nnodes, nedges;
  int64_t *from, *to;  // edges between nodes
  uint64_t *handle;    // per node: Go handle or 0
  int64_t *ref_node;   // per reference held by Go: node or -1
} ngp_graph;

extern int32_t ngp_gil_waiting, ngp_gil_held, ngp_attached;
void *ngp_alloc(size_t n);
void ngp_finish(void *op);
int64_t ngp_loop_call(void *loop, const char *method, uint64_t id);
void ngp_callback(void *fn, void *loop, int32_t cb, const uint8_t *in, ngp_ret *r);
void ngp_object(void *target, void *loop, int32_t op, const char *name, const uint8_t *in, ngp_ret *r);
void ngp_ret_free(ngp_ret *r);
void ngp_defer_decref(void *obj);
void *ngp_check_signals(void);
#endif
