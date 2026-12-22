// nanogopy C runtime. Everything that touches Python lives here. The code is
// the same for every extension; ngp_gen.h supplies the descriptor tables.
//
// Only stable-ABI functions are used, all looked up at import time, and
// PyObject is opaque, so one binary serves CPython 3.12+ (abi3) and the
// free-threaded 3.15+ builds (abi3t).
#ifndef _GNU_SOURCE
#define _GNU_SOURCE
#endif
#include <limits.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "ngp_types.h"
#include "ngp_api.h"
#include "_cgo_export.h"
#ifdef _WIN32
#include <windows.h>
#define NGP_EXPORT __declspec(dllexport)
#else
#include <dlfcn.h>
#include <pthread.h>
#include <unistd.h>
#define NGP_EXPORT __attribute__((visibility("default")))
#endif

#include "ngp_gen.h"

// ---------------------------------------------------------------- C API table

#define X(ret, name, args, added) ret (*name) args;
static struct { NGP_FUNCS(X) } py;
#undef X
#define X(name) static PyObject *name;
NGP_EXCS(X)
#undef X
static PyObject *Py_None, *Py_True, *Py_False;
static PyObject *module_type, *type_type;
static unsigned long py_version;

static void *lookup(const char *name) {
#ifdef _WIN32
  // Exactly one versioned Python DLL is normally loaded; use it directly.
  static HMODULE dll;
  static const char *const suffix[] = {"", "t", "_d", "t_d"};
  char buf[40];
  for (int v = 12; !dll && v < 100; v++)
    for (int s = 0; !dll && s < 4; s++) {
      snprintf(buf, sizeof buf, "python3%d%s.dll", v, suffix[s]);
      dll = GetModuleHandleA(buf);
    }
  return dll ? (void *)GetProcAddress(dll, name) : NULL;
#else
  return dlsym(RTLD_DEFAULT, name);
#endif
}

static int load_api(void) {
  char msg[200];
  void *p = lookup("Py_Version");
  const char *missing = p ? NULL : "Py_Version";
  py_version = p ? *(const unsigned long *)p : 0;
#define X(ret, name, args, added) \
  if (!(p = lookup(#name)) && added <= 12 && !missing) missing = #name; \
  memcpy(&py.name, &p, sizeof p);
  NGP_FUNCS(X)
#undef X
#define X(name) \
  if ((p = lookup(#name))) name = *(PyObject **)p; else if (!missing) missing = #name;
  NGP_EXCS(X)
#undef X
  Py_None = lookup("_Py_NoneStruct");
  if (!Py_None && !missing) missing = "None";
  module_type = lookup("PyModule_Type");
  type_type = lookup("PyType_Type");
  if ((!module_type || !type_type) && !missing) missing = "PyType_Type";
  if (missing) {
    if (py.PyErr_SetString && PyExc_ImportError) {
      snprintf(msg, sizeof msg, "%s requires CPython 3.12 or newer (missing %s)", NGP_NAME, missing);
      py.PyErr_SetString(PyExc_ImportError, msg);
    }
    return -1;
  }
  return 0;
}

// -------------------------------------------------------------- small helpers

static int raisef(PyObject *exc, const char *fmt, ...) {
  char buf[600];
  va_list ap;
  va_start(ap, fmt);
  vsnprintf(buf, sizeof buf, fmt, ap);
  va_end(ap);
  py.PyErr_SetString(exc, buf);
  return -1;
}

static void xdecref(PyObject *o) { if (o) py.Py_DecRef(o); }

// The real type of o. PyObject_IsInstance would trust a spoofed __class__.
static PyObject *type_of(PyObject *o) {
  if (py.Py_TYPE) return py.Py_TYPE(o);
  PyObject *t = py.PyObject_Type(o);
  py.Py_DecRef(t);  // kept alive by o
  return t;
}

enum { TF_LIST = 1 << 25, TF_TUPLE = 1 << 26, TF_BYTES = 1 << 27, TF_STR = 1 << 28, TF_DICT = 1 << 29, TF_LONG = 1 << 24 };
static unsigned long flags_of(PyObject *o) { return py.PyType_GetFlags(type_of(o)); }

static const char *type_name(PyObject *o, char *buf, size_t n) {
  PyObject *s = py.PyType_GetName(type_of(o));
  const char *u = s ? py.PyUnicode_AsUTF8AndSize(s, NULL) : NULL;
  snprintf(buf, n, "%s", u ? u : "?");
  if (!u) py.PyErr_Clear();
  xdecref(s);
  return buf;
}

static int expected(const char *what, PyObject *o) {
  char b[128];
  return raisef(PyExc_TypeError, "expected %s, got %s", what, type_name(o, b, sizeof b));
}

static PyObject *call1(PyObject *f, PyObject *a) { return py.PyObject_Vectorcall(f, &a, 1, NULL); }
static PyObject *call0(PyObject *f) { return py.PyObject_Vectorcall(f, NULL, 0, NULL); }
static PyObject *method0(PyObject *o, const char *name) {
  PyObject *m = py.PyObject_GetAttrString(o, name);
  PyObject *r = m ? call0(m) : NULL;
  xdecref(m);
  return r;
}
static PyObject *import_attr(const char *mod, const char *name) {
  PyObject *m = py.PyImport_ImportModule(mod);
  PyObject *r = m ? py.PyObject_GetAttrString(m, name) : NULL;
  xdecref(m);
  return r;
}

void *ngp_alloc(size_t n) { return malloc(n ? n : 1); }

// ------------------------------------------------- process and shutdown state

static int finalizing, forked, free_threaded;
int32_t ngp_attached;           // goroutines that are inside Python or on the way
static __thread int in_call;   // this thread is running a call from Python to Go
// For threads with an event loop: odd while in_call, and changed by each
// outermost call. Never freed, because loops refer to it from other threads.
static __thread uint64_t *call_seq;

static void call_begin(void) { if (!in_call++ && call_seq) __atomic_add_fetch(call_seq, 1, __ATOMIC_RELAXED); }
static void call_end(void) { if (!--in_call && call_seq) __atomic_add_fetch(call_seq, 1, __ATOMIC_RELAXED); }

static int unusable(void) {
  return __atomic_load_n(&finalizing, __ATOMIC_SEQ_CST) || __atomic_load_n(&forked, __ATOMIC_RELAXED);
}
#ifndef _WIN32
static void after_fork_child(void) { forked = 1; }
#endif

int32_t ngp_gil_waiting;  // see toPython in ngp_rt.go
int32_t ngp_gil_held;     // //py:hold-gil calls in progress

// Attaches a goroutine to Python. Fails during shutdown and after fork. Go must
// have called toPython.
static int enter(int *gil) {
  __atomic_add_fetch(&ngp_attached, 1, __ATOMIC_SEQ_CST);
  if (!unusable()) {
    *gil = py.PyGILState_Ensure();
    __atomic_sub_fetch(&ngp_gil_waiting, 1, __ATOMIC_RELAXED);
    return 1;
  }
  __atomic_sub_fetch(&ngp_gil_waiting, 1, __ATOMIC_RELAXED);
  __atomic_sub_fetch(&ngp_attached, 1, __ATOMIC_SEQ_CST);
  return 0;
}
static void leave(int gil) {
  py.PyGILState_Release(gil);
  __atomic_sub_fetch(&ngp_attached, 1, __ATOMIC_SEQ_CST);
}

// References dropped by Go while it does not hold the GIL. Pushed onto a
// lock-free stack, and drained at the start of the next call from Python or
// when the main thread next runs Python code.
typedef struct pending { struct pending *next; void *p; int is_view; } pending;
static pending *pending_head;
static int drain_soon(void *arg);

static void defer_release(void *p, int is_view) {
  pending *n = malloc(sizeof *n);
  if (!n) return;  // leak rather than crash
  n->p = p;
  n->is_view = is_view;
  pending *head = __atomic_load_n(&pending_head, __ATOMIC_RELAXED);
  do n->next = head;
  while (!__atomic_compare_exchange_n(&pending_head, &head, n, 1, __ATOMIC_RELEASE, __ATOMIC_RELAXED));
  if (head) return;  // already requested. n may be gone by now
  __atomic_add_fetch(&ngp_attached, 1, __ATOMIC_SEQ_CST);
  if (!unusable()) py.Py_AddPendingCall(drain_soon, NULL);  // needs no GIL; may fail if the queue is full
  __atomic_sub_fetch(&ngp_attached, 1, __ATOMIC_SEQ_CST);
}
void ngp_defer_decref(void *obj) { if (obj) defer_release(obj, 0); }

static void release_view(Py_buffer *v) { py.PyBuffer_Release(v); free(v); }

static void drain_pending(void) {
  if (!__atomic_load_n(&pending_head, __ATOMIC_RELAXED)) return;
  pending *n = __atomic_exchange_n(&pending_head, NULL, __ATOMIC_ACQUIRE);
  // Destructors must not disturb an exception the caller is handling.
  PyObject *exc = py.PyErr_GetRaisedException();
  while (n) {
    pending *next = n->next;
    if (n->is_view) release_view(n->p); else py.Py_DecRef(n->p);
    free(n);
    n = next;
  }
  if (exc) py.PyErr_SetRaisedException(exc);
}

static int drain_soon(void *arg) { (void)arg; drain_pending(); return 0; }

// ----------------------------------------------------------- Python-side types

typedef struct { uint64_t handle, addr; int32_t cls; } obj_data;
typedef struct { vectorcallfunc vectorcall; ngp_func *fn; uint64_t handle; } func_data;
typedef struct { uint64_t handle; const ngp_type *elem; } iter_data;

static PyObject *obj_type, *func_type, *iter_type;
static PyObject *classes[NGP_NCLASSES + 1], *enums[NGP_NENUMS + 1], *enum_maps[NGP_NENUMS + 1];
static PyObject *excs[NGP_NEXCS + 1], *go_errors, *async_launch, *async_iter, *async_current, *go_error, *go_panic, *method_type, *not_implemented;
static PyObject *dt_datetime, *dt_timedelta, *dt_timezone, *dt_utc, *dt_epoch;
static PyObject *mod_names[NGP_NMODS];
static ptrdiff_t obj_offset = -1;  // same for every subclass of obj_type

static obj_data *obj_of(PyObject *o) { return (obj_data *)((char *)o + obj_offset); }
static func_data *func_of(PyObject *o) { return py.PyObject_GetTypeData(o, func_type); }
static iter_data *iter_of(PyObject *o) { return py.PyObject_GetTypeData(o, iter_type); }

static int is_obj(PyObject *o) { return py.PyType_IsSubtype(type_of(o), obj_type); }

// A __del__ method or weakref callback can still see wrappers of a dead cycle.
static PyObject *gone(const char *what) {
  raisef(PyExc_ReferenceError, "the Go value of this %s object was already garbage-collected", what);
  return NULL;
}
static uint64_t handle_of(PyObject *o) {
  uint64_t h = __atomic_load_n(&obj_of(o)->handle, __ATOMIC_ACQUIRE);
  if (!h) {
    char b[128];
    if (obj_of(o)->cls < 0) gone(type_name(o, b, sizeof b));
    else raisef(PyExc_TypeError, "%s object is not initialized (was __init__ called?)", type_name(o, b, sizeof b));
  }
  return h;
}

static void free_object(PyObject *self) {
  PyObject *t = type_of(self);
  void (*tp_free)(void *) = (void (*)(void *))py.PyType_GetSlot(t, 74 /* Py_tp_free */);
  tp_free(self);
  py.Py_DecRef(t);
}
static void obj_dealloc(PyObject *self) {
  uint64_t h = obj_of(self)->handle;
  if (h && !forked) ngp_release(h);
  free_object(self);
}

static PyObject *new_object(int32_t cls, uint64_t handle, uint64_t addr) {
  PyObject *o = py.PyType_GenericAlloc(classes[cls], 0);
  if (!o) { ngp_release(handle); return NULL; }
  obj_data *d = obj_of(o);
  d->handle = handle;
  d->addr = addr;
  d->cls = cls;
  return o;
}

// Wrappers are equal when they refer to the same Go pointer.
static PyObject *obj_richcompare(PyObject *a, PyObject *b, int op) {
  if ((op != 2 /* EQ */ && op != 3 /* NE */) || !is_obj(b)) {
    py.Py_IncRef(not_implemented);
    return not_implemented;
  }
  obj_data *x = obj_of(a), *y = obj_of(b);
  int eq = a == b || (x->handle && y->handle && x->addr == y->addr && x->cls == y->cls);
  PyObject *r = eq == (op == 2) ? Py_True : Py_False;
  py.Py_IncRef(r);
  return r;
}
static Py_ssize_t obj_hash(PyObject *o) {
  uint64_t a = obj_of(o)->addr;
  Py_ssize_t h = (Py_ssize_t)((a ? a : (uint64_t)(uintptr_t)o) >> 3);
  return h == -1 ? -2 : h;
}

// ------------------------------------------------------- encoder: Python -> Go

typedef struct { void *p; int kind; } kept;  // 0 object, 1 buffer view, 2 reference handed to Go
typedef struct {
  uint8_t *p;
  size_t len, cap;
  kept *k;
  int nk, ck, depth;
  _Alignas(8) uint8_t sbuf[256];  // Go reads 8-byte values from it
  kept sk[8];
} encoder;

static void enc_init(encoder *e, int depth) {
  e->p = e->sbuf; e->len = 0; e->cap = sizeof e->sbuf;
  e->k = e->sk; e->nk = 0; e->ck = 8; e->depth = depth;
}
static void enc_free(encoder *e, int sent) {
  for (int i = 0; i < e->nk; i++) {
    if (e->k[i].kind == 1) release_view(e->k[i].p);
    else if (e->k[i].kind == 0 || !sent) py.Py_DecRef(e->k[i].p);
  }
  if (e->k != e->sk) free(e->k);
  if (e->p != e->sbuf) free(e->p);
}
static int enc_need(encoder *e, size_t n) {
  if (e->len + n <= e->cap) return 0;
  size_t cap = e->cap * 2 > e->len + n ? e->cap * 2 : e->len + n;
  uint8_t *p = e->p == e->sbuf ? malloc(cap) : realloc(e->p, cap);
  if (!p) { py.PyErr_NoMemory(); return -1; }
  if (e->p == e->sbuf) memcpy(p, e->sbuf, e->len);
  e->p = p;
  e->cap = cap;
  return 0;
}
static int put(encoder *e, uint64_t v) {
  if (enc_need(e, 8)) return -1;
  memcpy(e->p + e->len, &v, 8);
  e->len += 8;
  return 0;
}
static int put_f(encoder *e, double d) { uint64_t v; memcpy(&v, &d, 8); return put(e, v); }

// Steals p on success; the caller still owns it on failure.
static int keep(encoder *e, void *p, int kind) {
  if (e->nk == e->ck) {
    kept *k = malloc(sizeof(kept) * e->ck * 2);
    if (!k) { py.PyErr_NoMemory(); return -1; }
    memcpy(k, e->k, sizeof(kept) * e->nk);
    if (e->k != e->sk) free(e->k);
    e->k = k;
    e->ck *= 2;
  }
  e->k[e->nk].p = p;
  e->k[e->nk++].kind = kind;
  return 0;
}
// Arguments themselves are kept alive by the caller; nested objects are not.
static int keep_nested(encoder *e, PyObject *o) {
  if (e->depth == 0) return 0;
  if (keep(e, o, 0)) return -1;
  py.Py_IncRef(o);
  return 0;
}
static int put_raw(encoder *e, const void *p, Py_ssize_t n, PyObject *owner) {
  if (put(e, (uint64_t)n)) return -1;
  if (n > 128) return keep_nested(e, owner) || put(e, (uint64_t)(uintptr_t)p) ? -1 : 0;
  size_t pad = ((size_t)n + 7) & ~(size_t)7;
  if (put(e, 0) || enc_need(e, pad)) return -1;
  if (n) memcpy(e->p + e->len, p, n);
  e->len += pad;
  return 0;
}

static int int_range(const ngp_type *t) {
  return raisef(PyExc_OverflowError, "value out of range for %d-bit %s integer", t->size * 8,
                t->kind == K_INT ? "signed" : "unsigned");
}
static int get_num(const ngp_type *t, PyObject *o, uint64_t *out) {
  if (t->kind == K_INT) {
    int ov = 0;
    long long v = py.PyLong_AsLongLongAndOverflow(o, &ov);
    if (v == -1 && !ov && py.PyErr_Occurred()) return -1;
    int shift = 64 - t->size * 8;
    if (ov || (long long)((uint64_t)v << shift) >> shift != v) return int_range(t);
    *out = (uint64_t)v;
    return 0;
  }
  if (t->kind == K_UINT) {
    PyObject *i = py.PyNumber_Index(o);
    if (!i) return -1;
    unsigned long long v = py.PyLong_AsUnsignedLongLong(i);
    py.Py_DecRef(i);
    if (v == (unsigned long long)-1 && py.PyErr_Occurred()) {
      if (py.PyErr_ExceptionMatches(PyExc_OverflowError)) { py.PyErr_Clear(); return int_range(t); }
      return -1;
    }
    if (t->size < 8 && v >> (t->size * 8)) return int_range(t);
    *out = v;
    return 0;
  }
  double d = py.PyFloat_AsDouble(o);
  if (d == -1.0 && py.PyErr_Occurred()) return -1;
  memcpy(out, &d, 8);
  return 0;
}
static int packed(const ngp_type *t) { return t->kind == K_INT || t->kind == K_UINT || t->kind == K_FLOAT; }

static int enc(encoder *e, const ngp_type *t, PyObject *o);
static int enc_any(encoder *e, PyObject *o);

static void store(uint8_t *p, const ngp_type *t, uint64_t v) {
  if (t->kind == K_FLOAT && t->size == 4) {
    double d; memcpy(&d, &v, 8);
    float f = (float)d; memcpy(p, &f, 4);
    return;
  }
  switch (t->size) {
  case 1: { uint8_t x = (uint8_t)v; memcpy(p, &x, 1); break; }
  case 2: { uint16_t x = (uint16_t)v; memcpy(p, &x, 2); break; }
  case 4: { uint32_t x = (uint32_t)v; memcpy(p, &x, 4); break; }
  default: memcpy(p, &v, 8);
  }
}

// Encodes n items from a list, a tuple, or an array. t == NULL means `any`.
static int enc_items(encoder *e, const ngp_type *t, PyObject *seq, PyObject *const *arr, Py_ssize_t n) {
  int is_list = seq && (flags_of(seq) & TF_LIST);
  int pk = t && packed(t);
  size_t count_at = e->len, data_at;
  if (put(e, (uint64_t)n) || (pk && put(e, 0))) return -1;
  data_at = e->len;
  if (pk) {
    if (n > PTRDIFF_MAX / 16) { py.PyErr_NoMemory(); return -1; }
    size_t bytes = ((size_t)n * t->size + 7) & ~(size_t)7;
    if (enc_need(e, bytes)) return -1;
    e->len += bytes;
  }
  if (++e->depth > 200) return raisef(PyExc_RecursionError, "value is nested too deeply");
  Py_ssize_t i;
  int rc = 0;
  for (i = 0; i < n && !rc; i++) {
    PyObject *o;
    if (arr) { o = arr[i]; py.Py_IncRef(o); }
    else if (!is_list) { o = py.PyTuple_GetItem(seq, i); if (o) py.Py_IncRef(o); }
    else if (py.PyList_GetItemRef) o = py.PyList_GetItemRef(seq, i);
    else { o = py.PyList_GetItem(seq, i); if (o) py.Py_IncRef(o); }
    if (!o) {
      if (!is_list || !py.PyErr_ExceptionMatches(PyExc_IndexError)) return -1;
      py.PyErr_Clear();  // the list shrank while we were reading it
      break;
    }
    if (pk) {
      uint64_t v;
      rc = get_num(t, o, &v);
      if (!rc) store(e->p + data_at + i * t->size, t, v);
    } else {
      rc = t ? enc(e, t, o) : enc_any(e, o);
    }
    py.Py_DecRef(o);
  }
  e->depth--;
  if (rc) return -1;
  uint64_t cnt = (uint64_t)i;
  memcpy(e->p + count_at, &cnt, 8);
  if (pk) e->len = data_at + (((size_t)i * t->size + 7) & ~(size_t)7);
  return 0;
}

static int enc_seq(encoder *e, const ngp_type *t, PyObject *o) {
  unsigned long f = flags_of(o);
  if (f & TF_LIST) return enc_items(e, t, o, NULL, py.PyList_Size(o));
  if (f & TF_TUPLE) return enc_items(e, t, o, NULL, py.PyTuple_Size(o));
  // A str is a sequence of str, and iterating a dict drops its values. Both are nearly always mistakes.
  if (f & (TF_STR | TF_DICT) || ((f & TF_BYTES) && !(t && packed(t)))) return expected("a sequence", o);
  PyObject *l = py.PySequence_List(o);
  if (!l) return -1;
  int rc = enc_items(e, t, l, NULL, py.PyList_Size(l));
  py.Py_DecRef(l);
  return rc;
}

static int enc_map(encoder *e, const ngp_type *k, const ngp_type *v, PyObject *o) {
  PyObject *items = py.PyMapping_Items(o);
  if (!items) {
    if (!py.PyErr_ExceptionMatches(PyExc_AttributeError)) return -1;
    py.PyErr_Clear();
    return expected("a mapping", o);
  }
  Py_ssize_t n = py.PyList_Size(items);
  int rc = put(e, (uint64_t)n);
  if (++e->depth > 200) rc = raisef(PyExc_RecursionError, "value is nested too deeply");
  for (Py_ssize_t i = 0; i < n && !rc; i++) {
    PyObject *kv = py.PyList_GetItem(items, i);  // private list, borrowed is safe
    PyObject *a = kv && (flags_of(kv) & TF_TUPLE) && py.PyTuple_Size(kv) == 2 ? py.PyTuple_GetItem(kv, 0) : NULL;
    if (!a) { rc = py.PyErr_Occurred() ? -1 : expected("a mapping", o); break; }
    PyObject *b = py.PyTuple_GetItem(kv, 1);
    rc = k ? enc(e, k, a) || enc(e, v, b) : enc_any(e, a) || enc_any(e, b);
  }
  e->depth--;
  py.Py_DecRef(items);
  return rc ? -1 : 0;
}

static int format_matches(const char *f, const ngp_type *t, Py_ssize_t itemsize) {
  if (!f) f = "B";
  if (*f == '@' || *f == '=' || *f == '<') f++;
  if (!*f || f[1] || itemsize != t->size) return 0;
  const char *ok = t->kind == K_INT ? "bhilqn" : t->kind == K_UINT ? "BHILQN" : "fd";
  return strchr(ok, *f) != NULL;
}
static int enc_buffer(encoder *e, const ngp_type *elem, PyObject *o, int strict, int writable, int *done) {
  *done = 0;
  Py_buffer *v = calloc(1, sizeof *v);
  if (!v) { py.PyErr_NoMemory(); return -1; }
  // PyBUF_C_CONTIGUOUS | PyBUF_FORMAT, plus PyBUF_WRITABLE
  if (py.PyObject_GetBuffer(o, v, 0x38 | 0x4 | (writable ? 1 : 0))) {
    free(v);
    if (strict || !py.PyErr_ExceptionMatches(PyExc_ValueError)) {
      if (strict || !py.PyErr_ExceptionMatches(PyExc_BufferError)) return -1;
    }
    py.PyErr_Clear();
    return 0;
  }
  if (v->ndim != 1 || !format_matches(v->format, elem, v->itemsize)) {
    int nd = v->ndim;
    char fmt[16];
    snprintf(fmt, sizeof fmt, "%s", v->format ? v->format : "B");
    release_view(v);
    if (nd != 1) return raisef(PyExc_TypeError, "expected a 1-dimensional buffer, got %d dimensions", nd);
    if (strict)
      return raisef(PyExc_TypeError, "expected a buffer of %d-bit %s, got item format '%s'", elem->size * 8,
                    elem->kind == K_FLOAT ? "floats" : elem->kind == K_INT ? "signed integers" : "unsigned integers", fmt);
    return 0;
  }
  if (keep(e, v, 1)) { release_view(v); return -1; }
  *done = 1;
  Py_ssize_t n = v->len / v->itemsize;
  return put(e, (uint64_t)n) || put(e, n ? (uint64_t)(uintptr_t)v->buf : 0) ? -1 : 0;
}

static int enc_str(encoder *e, PyObject *o) {
  Py_ssize_t n;
  const char *s = py.PyUnicode_AsUTF8AndSize(o, &n);
  if (s) return put_raw(e, s, n, o);
  // Lone surrogates: undo the surrogateescape decoding applied to Go strings.
  py.PyErr_Clear();
  PyObject *b = py.PyUnicode_AsEncodedString(o, "utf-8", "surrogateescape");
  char *p;
  if (!b) return -1;
  if (py.PyBytes_AsStringAndSize(b, &p, &n) || keep(e, b, 0)) { py.Py_DecRef(b); return -1; }
  return put(e, (uint64_t)n) || put(e, n ? (uint64_t)(uintptr_t)p : 0) ? -1 : 0;
}

static int enc_bytes(encoder *e, PyObject *o) {
  Py_ssize_t n;
  char *p;
  if (flags_of(o) & TF_BYTES) return py.PyBytes_AsStringAndSize(o, &p, &n) ? -1 : put_raw(e, p, n, o);
  if (!py.PyObject_CheckBuffer(o)) return expected("a bytes-like object", o);
  Py_buffer *v = calloc(1, sizeof *v);
  if (!v) { py.PyErr_NoMemory(); return -1; }
  if (py.PyObject_GetBuffer(o, v, 0)) { free(v); return -1; }
  if (keep(e, v, 1)) { release_view(v); return -1; }
  return put(e, (uint64_t)v->len) || put(e, v->len ? (uint64_t)(uintptr_t)v->buf : 0) ? -1 : 0;
}

static int get_i64(PyObject *o, const char *attr, int64_t *out) {
  PyObject *v = py.PyObject_GetAttrString(o, attr);
  int ov;
  if (!v) return -1;
  *out = py.PyLong_AsLongLongAndOverflow(v, &ov);
  py.Py_DecRef(v);
  return *out == -1 && py.PyErr_Occurred() ? -1 : 0;
}
static int split_delta(PyObject *d, int64_t *secs, int64_t *us) {
  int64_t days;
  if (get_i64(d, "days", &days) || get_i64(d, "seconds", secs) || get_i64(d, "microseconds", us)) return -1;
  *secs += days * 86400;
  return 0;
}
static int is_a(PyObject *o, PyObject *type) { return py.PyType_IsSubtype(type_of(o), type); }

static int enc_time(encoder *e, PyObject *o) {
  int64_t secs, us, off = 0, off_us;
  if (!is_a(o, dt_datetime)) return expected("datetime.datetime", o);
  PyObject *aware, *tz = method0(o, "utcoffset");
  if (!tz) return -1;
  if (tz == Py_None) {  // naive values mean local time, as in Python itself
    py.Py_DecRef(tz);
    aware = method0(o, "astimezone");
    tz = aware ? method0(aware, "utcoffset") : NULL;
    if (!tz) { xdecref(aware); return -1; }
  } else {
    aware = o;
    py.Py_IncRef(o);
  }
  int rc = split_delta(tz, &off, &off_us);
  py.Py_DecRef(tz);
  PyObject *sub = rc ? NULL : py.PyObject_GetAttrString(aware, "__sub__");
  PyObject *d = sub ? call1(sub, dt_epoch) : NULL;
  xdecref(sub);
  py.Py_DecRef(aware);
  if (!d) return -1;
  rc = split_delta(d, &secs, &us);
  py.Py_DecRef(d);
  return rc || put(e, (uint64_t)secs) || put(e, (uint64_t)(us * 1000)) || put(e, (uint64_t)off) ? -1 : 0;
}
static int enc_duration(encoder *e, PyObject *o) {
  int64_t secs, us;
  if (!is_a(o, dt_timedelta)) return expected("datetime.timedelta", o);
  if (split_delta(o, &secs, &us)) return -1;
  if (secs > 9223372035LL || secs < -9223372036LL)
    return raisef(PyExc_OverflowError, "timedelta is out of range for a Go duration");
  return put(e, (uint64_t)(secs * 1000000000LL + us * 1000));
}

// Tags for dynamically typed values; keep in sync with ngp_rt.go.
enum { A_NIL, A_BOOL, A_INT, A_FLOAT, A_STR, A_BYTES, A_LIST, A_DICT, A_OBJ, A_UINT, A_COMPLEX, A_TIME, A_DURATION, A_PY };

static int enc_any(encoder *e, PyObject *o) {
  if (o == Py_None) return put(e, A_NIL);
  if (o == Py_True || o == Py_False) return put(e, A_BOOL) || put(e, o == Py_True) ? -1 : 0;
  unsigned long f = flags_of(o);
  if (f & TF_LONG) {
    int ov;
    long long v = py.PyLong_AsLongLongAndOverflow(o, &ov);
    if (v == -1 && !ov && py.PyErr_Occurred()) return -1;
    if (!ov) return put(e, A_INT) || put(e, (uint64_t)v) ? -1 : 0;
    unsigned long long u = py.PyLong_AsUnsignedLongLong(o);
    if (u == (unsigned long long)-1 && py.PyErr_Occurred()) return -1;
    return put(e, A_UINT) || put(e, u) ? -1 : 0;
  }
  if (f & TF_STR) return put(e, A_STR) || enc_str(e, o) ? -1 : 0;
  if (f & TF_BYTES) return put(e, A_BYTES) || enc_bytes(e, o) ? -1 : 0;
  if (f & (TF_LIST | TF_TUPLE)) return put(e, A_LIST) || enc_seq(e, NULL, o) ? -1 : 0;
  if (f & TF_DICT) return put(e, A_DICT) || enc_map(e, NULL, NULL, o) ? -1 : 0;
  if (is_obj(o)) {
    uint64_t h = handle_of(o);
    return !h || keep_nested(e, o) || put(e, A_OBJ) || put(e, (uint64_t)obj_of(o)->cls) || put(e, h) ? -1 : 0;
  }
  if (is_a(o, dt_datetime)) return put(e, A_TIME) || enc_time(e, o) ? -1 : 0;
  if (is_a(o, dt_timedelta)) return put(e, A_DURATION) || enc_duration(e, o) ? -1 : 0;
  // float and its subclasses, then anything with __float__ (NumPy scalars).
  double d = py.PyFloat_AsDouble(o);
  if (d == -1.0 && py.PyErr_Occurred()) {
    py.PyErr_Clear();
    char b[128];
    return raisef(PyExc_TypeError, "cannot convert %s to a Go value", type_name(o, b, sizeof b));
  }
  return put(e, A_FLOAT) || put_f(e, d) ? -1 : 0;
}

static int enc_ref(encoder *e, PyObject *o) {
  if (keep(e, o, 2)) return -1;
  py.Py_IncRef(o);  // now owned by Go
  if (put(e, (uint64_t)(uintptr_t)o)) return -1;
  // Remember the event loop that runs here, in case o turns out to be async.
  static int loops;
  if (!loops) {
    PyObject *mods = py.PyImport_GetModuleDict();
    if (!py.PyDict_GetItemString(mods, "asyncio") && !py.PyDict_GetItemString(mods, "trio")) return put(e, 0);
    loops = 1;
  }
  PyObject *loop = call0(async_current);
  if (!loop) return -1;
  if (loop == Py_None) { py.Py_DecRef(loop); return put(e, 0); }
  if (keep(e, loop, 2)) { py.Py_DecRef(loop); return -1; }
  return put(e, (uint64_t)(uintptr_t)loop);
}

static int enc(encoder *e, const ngp_type *t, PyObject *o) {
  uint64_t v;
  switch (t->kind) {
  case K_BOOL:
    if (o != Py_True && o != Py_False) return expected("bool", o);
    return put(e, o == Py_True);
  case K_INT: case K_UINT: case K_FLOAT:
    return get_num(t, o, &v) ? -1 : put(e, v);
  case K_COMPLEX: {
    double re = py.PyComplex_RealAsDouble(o);
    if (re == -1.0 && py.PyErr_Occurred()) return -1;
    double im = py.PyComplex_ImagAsDouble(o);
    if (im == -1.0 && py.PyErr_Occurred()) return -1;
    return put_f(e, re) || put_f(e, im) ? -1 : 0;
  }
  case K_STR: return flags_of(o) & TF_STR ? enc_str(e, o) : expected("str", o);
  case K_BYTES: return enc_bytes(e, o);
  case K_ENUM: return enc(e, t->elem, o);
  case K_ARRAY: case K_SLICE: {
    size_t at = e->len;
    int done = 0;
    if (packed(t->elem) && !(flags_of(o) & (TF_LIST | TF_TUPLE)) && py.PyObject_CheckBuffer(o) &&
        enc_buffer(e, t->elem, o, 0, 0, &done)) return -1;
    if (!done && enc_seq(e, t->elem, o)) return -1;
    memcpy(&v, e->p + at, 8);
    if (t->kind == K_ARRAY && (int64_t)v != t->len)
      return raisef(PyExc_ValueError, "expected %lld items, got %lld", (long long)t->len, (long long)v);
    return 0;
  }
  case K_BORROW: case K_INOUT: {
    int done;
    if (t->kind == K_BORROW && (flags_of(o) & (TF_LIST | TF_TUPLE))) return enc_seq(e, t->elem, o);
    if (!py.PyObject_CheckBuffer(o)) return expected(t->kind == K_INOUT ? "a writable buffer" : "a buffer", o);
    return enc_buffer(e, t->elem, o, 1, t->kind == K_INOUT, &done);
  }
  case K_MAP: return enc_map(e, t->key, t->elem, o);
  case K_CLASS:
    if (o == Py_None && t->nilable) return put(e, 0);
    if (!is_a(o, classes[t->idx])) return expected(ngp_classes[t->idx].name, o);
    v = handle_of(o);
    return !v || keep_nested(e, o) || put(e, v) ? -1 : 0;
  case K_IFACE: {
    if (o == Py_None) return put(e, 0);
    if (is_obj(o) && obj_of(o)->cls < 0) return handle_of(o) ? 0 : -1;
    if (is_obj(o) && obj_of(o)->handle)
      return keep_nested(e, o) || put(e, 1) || put(e, (uint64_t)obj_of(o)->cls) || put(e, obj_of(o)->handle) ? -1 : 0;
    const ngp_class *c = &ngp_classes[t->idx];
    if (!c->duck) return expected(c->name, o);
    for (const char *const *m = c->duck; *m; m++) {
      PyObject *a = py.PyObject_GetAttrString(o, *m);
      if (!a) py.PyErr_Clear();
      int ok = a && py.PyCallable_Check(a);
      xdecref(a);
      if (!ok) {
        char b[128];
        return raisef(PyExc_TypeError, "%s does not implement %s (missing method %s)", type_name(o, b, sizeof b), c->name, *m);
      }
    }
    return put(e, 2) || enc_ref(e, o) ? -1 : 0;
  }
  case K_FUNC:
    if (o == Py_None) return put(e, 0);
    if (!py.PyCallable_Check(o)) return expected("a callable", o);
    return enc_ref(e, o);
  case K_OBJECT: return o == Py_None ? put(e, 0) : enc_ref(e, o);
  case K_TIME: return enc_time(e, o);
  case K_DURATION: return enc_duration(e, o);
  case K_ANY: return enc_any(e, o);
  case K_OPT:
    if (o == Py_None) return put(e, 0);
    return put(e, 1) || enc(e, t->elem, o) ? -1 : 0;
  case K_TUPLE: {  // callback with several results
    if (!(flags_of(o) & TF_TUPLE) || py.PyTuple_Size(o) != t->nitems)
      return raisef(PyExc_TypeError, "expected a tuple of %d values", t->nitems);
    e->depth++;
    for (int i = 0; i < t->nitems; i++)
      if (enc(e, t->items[i], py.PyTuple_GetItem(o, i))) return -1;
    e->depth--;
    return 0;
  }
  }
  return raisef(PyExc_TypeError, "unsupported argument kind");
}

// ------------------------------------------------------- decoder: Go -> Python

static uint64_t get(const uint8_t **p) { uint64_t v; memcpy(&v, *p, 8); *p += 8; return v; }
static double get_f(const uint8_t **p) { double d; memcpy(&d, *p, 8); *p += 8; return d; }
static const uint8_t *get_raw(const uint8_t **p, size_t size, uint64_t *n) {
  *n = get(p);
  const uint8_t *q = (const uint8_t *)(uintptr_t)get(p);
  if (!q) { q = *p; *p += (*n * size + 7) & ~(uint64_t)7; }
  return q;
}
static PyObject *num_to_py(const ngp_type *t, const uint8_t *p) {
  if (t->kind == K_FLOAT) {
    if (t->size == 4) { float f; memcpy(&f, p, 4); return py.PyFloat_FromDouble(f); }
    double d; memcpy(&d, p, 8); return py.PyFloat_FromDouble(d);
  }
#define N(T, F) { T x; memcpy(&x, p, sizeof x); return py.F(x); }
  if (t->kind == K_INT) switch (t->size) {
    case 1: N(int8_t, PyLong_FromLongLong) case 2: N(int16_t, PyLong_FromLongLong)
    case 4: N(int32_t, PyLong_FromLongLong) default: N(int64_t, PyLong_FromLongLong)
  }
  switch (t->size) {
    case 1: N(uint8_t, PyLong_FromUnsignedLongLong) case 2: N(uint16_t, PyLong_FromUnsignedLongLong)
    case 4: N(uint32_t, PyLong_FromUnsignedLongLong) default: N(uint64_t, PyLong_FromUnsignedLongLong)
  }
#undef N
}

static PyObject *timedelta(int64_t days, int64_t secs, int64_t us) {
  PyObject *a[3] = {py.PyLong_FromLongLong(days), py.PyLong_FromLongLong(secs), py.PyLong_FromLongLong(us)};
  PyObject *r = a[0] && a[1] && a[2] ? py.PyObject_Vectorcall(dt_timedelta, a, 3, NULL) : NULL;
  for (int i = 0; i < 3; i++) xdecref(a[i]);
  return r;
}
static PyObject *dec_time(const uint8_t **p) {
  int64_t s = (int64_t)get(p), ns = (int64_t)get(p), off = (int64_t)get(p);
  PyObject *d = timedelta(0, s, ns / 1000);
  PyObject *add = d ? py.PyObject_GetAttrString(dt_epoch, "__add__") : NULL;
  PyObject *r = add ? call1(add, d) : NULL;
  xdecref(add);
  xdecref(d);
  if (!r || !off) return r;
  PyObject *delta = timedelta(0, off, 0);
  PyObject *tz = delta ? call1(dt_timezone, delta) : NULL;
  PyObject *m = tz ? py.PyObject_GetAttrString(r, "astimezone") : NULL;
  PyObject *out = m ? call1(m, tz) : NULL;
  xdecref(m); xdecref(tz); xdecref(delta);
  py.Py_DecRef(r);
  return out;
}
static PyObject *new_func(ngp_func *fn, uint64_t handle);
static PyObject *new_iter(const ngp_type *elem, uint64_t handle);
static PyObject *dec(const ngp_type *t, const uint8_t **p);

// Takes a new reference to an object that Go keeps alive meanwhile.
static PyObject *borrowed(uint64_t p) {
  PyObject *o = p ? (PyObject *)(uintptr_t)p : Py_None;
  py.Py_IncRef(o);
  return o;
}
static PyObject *dec_any(const uint8_t **p) {
  uint64_t n;
  const uint8_t *q;
  switch (get(p)) {
  case A_BOOL: return py.PyBool_FromLong((long)get(p));
  case A_INT: return py.PyLong_FromLongLong((int64_t)get(p));
  case A_UINT: return py.PyLong_FromUnsignedLongLong(get(p));
  case A_FLOAT: return py.PyFloat_FromDouble(get_f(p));
  case A_COMPLEX: { double re = get_f(p); return py.PyComplex_FromDoubles(re, get_f(p)); }
  case A_STR: q = get_raw(p, 1, &n); return py.PyUnicode_DecodeUTF8((const char *)q, (Py_ssize_t)n, "surrogateescape");
  case A_BYTES: q = get_raw(p, 1, &n); return py.PyBytes_FromStringAndSize((const char *)q, (Py_ssize_t)n);
  case A_TIME: return dec_time(p);
  case A_DURATION: return timedelta(0, 0, (int64_t)get(p) / 1000);
  case A_PY: return borrowed(get(p));
  case A_OBJ: { int32_t c = (int32_t)get(p); uint64_t h = get(p); return new_object(c, h, get(p)); }
  case A_LIST: {
    n = get(p);
    PyObject *l = py.PyList_New((Py_ssize_t)n);
    for (uint64_t i = 0; l && i < n; i++) {
      PyObject *o = dec_any(p);
      if (!o) { py.Py_DecRef(l); return NULL; }
      py.PyList_SetItem(l, (Py_ssize_t)i, o);
    }
    return l;
  }
  case A_DICT: {
    n = get(p);
    PyObject *d = py.PyDict_New();
    for (uint64_t i = 0; d && i < n; i++) {
      PyObject *k = dec_any(p), *v = k ? dec_any(p) : NULL;
      int rc = v ? py.PyDict_SetItem(d, k, v) : -1;
      xdecref(k); xdecref(v);
      if (rc) { py.Py_DecRef(d); return NULL; }
    }
    return d;
  }
  default: py.Py_IncRef(Py_None); return Py_None;
  }
}

static PyObject *dec(const ngp_type *t, const uint8_t **p) {
  uint64_t n;
  const uint8_t *q;
  switch (t->kind) {
  case K_BOOL: return py.PyBool_FromLong((long)get(p));
  case K_INT: return py.PyLong_FromLongLong((int64_t)get(p));
  case K_UINT: return py.PyLong_FromUnsignedLongLong(get(p));
  case K_FLOAT: return py.PyFloat_FromDouble(get_f(p));
  case K_COMPLEX: { double re = get_f(p); return py.PyComplex_FromDoubles(re, get_f(p)); }
  case K_STR: q = get_raw(p, 1, &n); return py.PyUnicode_DecodeUTF8((const char *)q, (Py_ssize_t)n, "surrogateescape");
  case K_BYTES: q = get_raw(p, 1, &n); return py.PyBytes_FromStringAndSize((const char *)q, (Py_ssize_t)n);
  case K_ENUM: {
    PyObject *v = dec(t->elem, p);
    PyObject *m = v ? py.PyDict_GetItemWithError(enum_maps[t->idx], v) : NULL;
    if (!m) return v && py.PyErr_Occurred() ? (py.Py_DecRef(v), NULL) : v;  // unnamed value stays plain
    py.Py_IncRef(m);
    py.Py_DecRef(v);
    return m;
  }
  case K_SLICE: case K_ARRAY: {
    int pk = packed(t->elem);
    if (pk) q = get_raw(p, t->elem->size, &n); else { q = NULL; n = get(p); }
    PyObject *l = py.PyList_New((Py_ssize_t)n);
    for (uint64_t i = 0; l && i < n; i++) {
      PyObject *o = pk ? num_to_py(t->elem, q + i * t->elem->size) : dec(t->elem, p);
      if (!o) { py.Py_DecRef(l); return NULL; }
      py.PyList_SetItem(l, (Py_ssize_t)i, o);
    }
    return l;
  }
  case K_MEMVIEW: {
    static const char *const fmt[3][4] = {{"b", "h", "i", "q"}, {"B", "H", "I", "Q"}, {0, 0, "f", "d"}};
    int s = t->elem->size;
    q = get_raw(p, s, &n);
    PyObject *b = py.PyByteArray_FromStringAndSize((const char *)q, (Py_ssize_t)(n * s));
    PyObject *v = b ? py.PyMemoryView_FromObject(b) : NULL;
    xdecref(b);
    PyObject *cast = v ? py.PyObject_GetAttrString(v, "cast") : NULL;
    PyObject *f = cast ? py.PyUnicode_FromString(fmt[t->elem->kind - K_INT][s == 1 ? 0 : s == 2 ? 1 : s == 4 ? 2 : 3]) : NULL;
    PyObject *r = f ? call1(cast, f) : NULL;
    xdecref(f); xdecref(cast); xdecref(v);
    return r;
  }
  case K_MAP: {
    n = get(p);
    PyObject *d = py.PyDict_New();
    for (uint64_t i = 0; d && i < n; i++) {
      PyObject *k = dec(t->key, p), *v = k ? dec(t->elem, p) : NULL;
      int rc = v ? py.PyDict_SetItem(d, k, v) : -1;
      xdecref(k); xdecref(v);
      if (rc) { py.Py_DecRef(d); return NULL; }
    }
    return d;
  }
  case K_CLASS: {
    uint64_t h = get(p), addr = get(p);
    if (h) return new_object(t->idx, h, addr);
    break;
  }
  case K_IFACE: {
    uint64_t tag = get(p);
    if (tag == 1) { int32_t c = (int32_t)get(p); uint64_t h = get(p); return new_object(c, h, get(p)); }
    if (tag == 2) return borrowed(get(p));
    break;
  }
  case K_OBJECT: return borrowed(get(p));
  case K_FUNC: { uint64_t h = get(p); if (h) return new_func(t->fn, h); break; }
  case K_ITER: { uint64_t h = get(p); if (h) return new_iter(t->elem, h); break; }
  case K_TIME: return dec_time(p);
  case K_DURATION: return timedelta(0, 0, (int64_t)get(p) / 1000);
  case K_ANY: return dec_any(p);
  case K_OPT: if (get(p)) return dec(t->elem, p); break;
  case K_TUPLE: {
    PyObject *r = py.PyTuple_New(t->nitems);
    for (int i = 0; r && i < t->nitems; i++) {
      PyObject *o = dec(t->items[i], p);
      if (!o) { py.Py_DecRef(r); return NULL; }
      py.PyTuple_SetItem(r, i, o);
    }
    return r;
  }
  }
  py.Py_IncRef(Py_None);
  return Py_None;
}

// ------------------------------------------------------------ calling into Go

static void raise_reply(ngp_frame *f) {
  const uint8_t *p = f->out;
  uint64_t n;
  if (f->status == NGP_STOP) return;
  if (f->status == NGP_PYEXC) {
    py.Py_IncRef(f->exc);
    py.PyErr_SetRaisedException(f->exc);
    return;
  }
  const char *s = (const char *)get_raw(&p, 1, &n);
  PyObject *msg = py.PyUnicode_DecodeUTF8(s, (Py_ssize_t)n, "surrogateescape");
  if (!msg) return;
  if (f->status == NGP_PANIC) {
    PyObject *exc = call1(go_panic, msg);
    s = (const char *)get_raw(&p, 1, &n);
    PyObject *stack = exc ? py.PyUnicode_DecodeUTF8(s, (Py_ssize_t)n, "surrogateescape") : NULL;
    if (stack && !py.PyObject_SetAttrString(exc, "stack", stack)) py.PyErr_SetRaisedException(exc);
    else xdecref(exc);
    xdecref(stack);
  } else {
    PyObject *cls = f->status == NGP_TYPEERR ? PyExc_TypeError : f->status == NGP_VALUEERR ? PyExc_ValueError : f->errcls >= 0 ? excs[f->errcls] : go_error;
    py.PyErr_SetObject(cls, msg);
  }
  py.Py_DecRef(msg);
}

// Runs a thunk and converts the reply. With `ctor`, stores the new Go object
// in it and returns None.
static PyObject *invoke(int32_t thunk, encoder *e, int hold_gil, const ngp_type *ret, PyObject *ctor, int32_t cls) {
  uint64_t out[64];
  ngp_frame f = {.in = e->p, .out = (uint8_t *)out, .out_cap = sizeof out};
  PyObject *r = NULL;
  if (forked) {
    enc_free(e, 0);
    raisef(PyExc_RuntimeError, "%s cannot be used after fork(): the Go runtime does not survive it. "
           "Use the 'spawn' or 'forkserver' multiprocessing start method", NGP_NAME);
    return NULL;
  }
  call_begin();
  if (hold_gil) {
    __atomic_add_fetch(&ngp_gil_held, 1, __ATOMIC_SEQ_CST);
    ngp_dispatch(thunk, &f);
    __atomic_sub_fetch(&ngp_gil_held, 1, __ATOMIC_SEQ_CST);
  } else {
    void *ts = py.PyEval_SaveThread();
    ngp_dispatch(thunk, &f);
    py.PyEval_RestoreThread(ts);
  }
  call_end();
  enc_free(e, 1);
  if (f.status != NGP_OK) {
    raise_reply(&f);
  } else if (ctor) {
    const uint8_t *p = f.out;
    uint64_t h = get(&p), addr = get(&p), zero = 0;
    obj_data *d = obj_of(ctor);
    if (!h) raisef(go_error, "constructor returned nil");
    else {
      d->addr = addr;
      d->cls = cls;
      if (__atomic_compare_exchange_n(&d->handle, &zero, h, 0, __ATOMIC_RELEASE, __ATOMIC_RELAXED)) r = Py_None;
      else { ngp_release(h); raisef(PyExc_TypeError, "object is already initialized"); }
    }
    if (r) py.Py_IncRef(r);
  } else if (ret) {
    const uint8_t *p = f.out;
    r = dec(ret, &p);
  } else {
    py.Py_IncRef(Py_None);
    r = Py_None;
  }
  if (f.out != (uint8_t *)out) free(f.out);
  if (f.hold) ngp_unhold(f.hold);
  return r;
}

// ------------------------------------------------------- calls that are awaited

// See doc/async.md. `done(value, exception)` is called when Go has finished.
typedef struct {
  ngp_frame f;
  uint64_t out[32];
  encoder e;               // the arguments, which stay valid until the end
  PyObject *done, *owner;  // owner keeps the call's direct arguments alive
  const ngp_type *ret;
} async_op;
static __thread PyObject *async_done, *async_owner;  // borrowed; set for the next call only

static PyObject *start_async(int32_t thunk, encoder *e, const ngp_type *ret, PyObject *done, PyObject *owner) {
  async_op *op = forked ? NULL : malloc(sizeof *op);
  if (!op) {
    enc_free(e, 0);
    raisef(PyExc_RuntimeError, "%s cannot start a goroutine", NGP_NAME);
    return NULL;
  }
  op->e = *e;
  if (e->p == e->sbuf) op->e.p = op->e.sbuf;
  if (e->k == e->sk) op->e.k = op->e.sk;
  op->f = (ngp_frame){.in = op->e.p, .out = (uint8_t *)op->out, .out_cap = sizeof op->out};
  op->ret = ret;
  py.Py_IncRef(op->done = done);
  py.Py_IncRef(op->owner = owner);
  return py.PyLong_FromUnsignedLongLong(ngp_start(op, thunk, &op->f));
}

// Called by the goroutine at its end.
void ngp_finish(void *p) {
  async_op *op = p;
  int gil;
  if (!enter(&gil)) return;  // the process is ending
  PyObject *a[2] = {NULL, NULL};
  enc_free(&op->e, 1);
  if (op->f.status == NGP_STOP) {
    a[1] = call0(PyExc_StopAsyncIteration);
  } else if (op->f.status != NGP_OK) {
    raise_reply(&op->f);
  } else if (op->ret) {
    const uint8_t *out = op->f.out;
    a[0] = dec(op->ret, &out);
  } else {
    py.Py_IncRef(a[0] = Py_None);
  }
  if (!a[0] && !a[1]) a[1] = py.PyErr_GetRaisedException();
  for (int i = 0; i < 2; i++) if (!a[i]) py.Py_IncRef(a[i] = Py_None);
  if (op->f.out != (uint8_t *)op->out) free(op->f.out);
  if (op->f.hold) ngp_unhold(op->f.hold);
  PyObject *r = py.PyObject_Vectorcall(op->done, a, 2, NULL);
  if (!r) py.PyErr_Clear();
  xdecref(r);
  py.Py_DecRef(a[0]); py.Py_DecRef(a[1]); py.Py_DecRef(op->done); py.Py_DecRef(op->owner);
  free(op);
  leave(gil);
}

// Prefixes a conversion error with the function and argument it belongs to.
static void name_argument(const ngp_func *fn, const char *arg) {
  PyObject *exc = py.PyErr_GetRaisedException();
  if (!exc) return;
  PyObject *t = type_of(exc);
  if (t == PyExc_TypeError || t == PyExc_ValueError || t == PyExc_OverflowError) {
    PyObject *s = py.PyObject_Str(exc);
    const char *u = s ? py.PyUnicode_AsUTF8AndSize(s, NULL) : NULL;
    if (u) {
      raisef(t, "%s() argument '%s': %s", fn->qualname, arg, u);
      py.Py_DecRef(s);
      py.Py_DecRef(exc);
      return;
    }
    xdecref(s);
    py.PyErr_Clear();
  }
  py.PyErr_SetRaisedException(exc);
}

#define MAX_PARAMS 64
#define NARGS(n) ((Py_ssize_t)((n) & ~((size_t)1 << (8 * sizeof(size_t) - 1))))

// Returns a coroutine that makes the call when it is awaited.
static PyObject *launch(PyObject *callable, PyObject *const *args, Py_ssize_t npos, PyObject *kwnames) {
  PyObject *t = py.PyTuple_New(npos), *kw = py.PyDict_New(), *r = NULL;
  int ok = t && kw;
  for (Py_ssize_t i = 0; ok && i < npos; i++) { py.Py_IncRef(args[i]); py.PyTuple_SetItem(t, i, args[i]); }
  for (Py_ssize_t i = 0; ok && kwnames && i < py.PyTuple_Size(kwnames); i++)
    ok = !py.PyDict_SetItem(kw, py.PyTuple_GetItem(kwnames, i), args[npos + i]);
  if (ok) {
    PyObject *a[3] = {callable, t, kw};
    r = py.PyObject_Vectorcall(async_launch, a, 3, NULL);
  }
  xdecref(t); xdecref(kw);
  return r;
}

static PyObject *func_vectorcall(PyObject *callable, PyObject *const *args, size_t nargsf, PyObject *kwnames) {
  func_data *fd = func_of(callable);
  ngp_func *fn = fd->fn;
  Py_ssize_t npos = NARGS(nargsf), nkw = kwnames ? py.PyTuple_Size(kwnames) : 0;
  PyObject *self = NULL, *slots[MAX_PARAMS];
  PyObject *const *kwvals = args + npos;
  int np = fn->nparams, var = fn->flags & F_VARARGS ? np - 1 : -1;
  int fixed = var >= 0 ? var : np;
  encoder e;
  PyObject *done = async_done, *owner = async_owner;
  async_done = async_owner = NULL;
  if (fn->flags & F_ASYNC && !done) return launch(callable, args, npos, kwnames);
  drain_pending();

  if (fn->flags & F_METHOD) {
    if (npos < 1 || !is_a(args[0], classes[fn->cls])) {
      raisef(PyExc_TypeError, "%s() requires a '%s' object as first argument", fn->qualname, ngp_classes[fn->cls].name);
      return NULL;
    }
    self = args[0];
    args++;
    npos--;
  }
  if (fn->flags & F_FIELDS ? npos > 0 : npos > fixed && var < 0) {
    raisef(PyExc_TypeError, "%s() takes at most %d positional argument%s but %d %s given", fn->qualname,
           fn->flags & F_FIELDS ? 0 : fixed, fixed == 1 ? "" : "s", (int)npos, npos == 1 ? "was" : "were");
    return NULL;
  }
  Py_ssize_t direct = npos < fixed ? npos : fixed;
  for (int i = 0; i < fixed; i++) slots[i] = i < direct ? args[i] : NULL;
  for (Py_ssize_t k = 0; k < nkw; k++) {
    const char *kw = py.PyUnicode_AsUTF8AndSize(py.PyTuple_GetItem(kwnames, k), NULL);
    int i = 0;
    if (!kw) return NULL;
    while (i < fixed && strcmp(kw, fn->params[i].name)) i++;
    if (i == fixed || slots[i]) {
      raisef(PyExc_TypeError, i == fixed ? "%s() got an unexpected keyword argument '%s'"
                                         : "%s() got multiple values for argument '%s'", fn->qualname, kw);
      return NULL;
    }
    slots[i] = kwvals[k];
  }

  enc_init(&e, 0);
  if (fn->flags & F_CLOSURE) {
    if (!fd->handle) { gone(fn->qualname); goto fail; }
    if (put(&e, fd->handle)) goto fail;
  } else if (self && !(fn->flags & F_CTOR)) {
    uint64_t h = handle_of(self);
    if (!h || put(&e, h)) goto fail;
  } else if (self && obj_of(self)->handle) {
    raisef(PyExc_TypeError, "%s object is already initialized", ngp_classes[fn->cls].name);
    goto fail;
  }
  if (fn->flags & F_FIELDS) {  // T(field=value): create a zero value, then assign
    PyObject *r = invoke(fn->thunk, &e, 0, NULL, self, fn->cls);
    for (int i = 0; r && i < fixed; i++)
      if (slots[i] && py.PyObject_SetAttrString(self, fn->params[i].name, slots[i])) {
        py.Py_DecRef(r);
        r = NULL;
      }
    return r;
  }
  for (int i = 0; i < fixed; i++) {
    PyObject *a = slots[i] ? slots[i] : fn->defaults ? fn->defaults[i] : NULL;
    if (!a) {
      raisef(PyExc_TypeError, "%s() missing required argument '%s'", fn->qualname, fn->params[i].name);
      goto fail;
    }
    if (enc(&e, fn->params[i].type, a)) {
      if (fn->flags & F_BINARY && py.PyErr_ExceptionMatches(PyExc_TypeError)) {
        py.PyErr_Clear();  // let Python try the other operand
        enc_free(&e, 0);
        py.Py_IncRef(not_implemented);
        return not_implemented;
      }
      name_argument(fn, fn->params[i].name);
      goto fail;
    }
  }
  if (var >= 0) {
    Py_ssize_t extra = npos > fixed ? npos - fixed : 0;
    static PyObject *const none[1];
    if (enc_items(&e, fn->params[var].type->elem, NULL, extra ? args + fixed : none, extra)) {
      name_argument(fn, fn->params[var].name);
      goto fail;
    }
  }
  if (fn->flags & F_ASYNC) return start_async(fn->thunk, &e, fn->ret, done, owner);
  PyObject *r = invoke(fn->thunk, &e, fn->flags & F_HOLD_GIL, fn->ret, fn->flags & F_CTOR ? self : NULL, fn->cls);
  if (r && r != Py_None && fn->flags & F_ASYNC_ITER) {
    PyObject *it = r;
    r = call1(async_iter, it);
    py.Py_DecRef(it);
  }
  return r;
fail:
  enc_free(&e, 0);
  return NULL;
}

// --------------------------------------------------------- the function type

static PyObject *new_func(ngp_func *fn, uint64_t handle) {
  PyObject *o = py.PyType_GenericAlloc(func_type, 0);
  if (!o) { if (handle) ngp_release(handle); return NULL; }
  func_data *d = func_of(o);
  d->vectorcall = func_vectorcall;
  d->fn = fn;
  d->handle = handle;
  return o;
}
static void func_dealloc(PyObject *o) {
  uint64_t h = func_of(o)->handle;
  if (h && !forked) ngp_release(h);
  free_object(o);
}
static PyObject *func_get(PyObject *self, PyObject *obj, PyObject *type) {
  (void)type;
  if (!obj || obj == Py_None || !(func_of(self)->fn->flags & F_METHOD)) { py.Py_IncRef(self); return self; }
  PyObject *a[2] = {self, obj};
  return py.PyObject_Vectorcall(method_type, a, 2, NULL);
}
static PyObject *func_repr(PyObject *self) {
  char b[300];
  snprintf(b, sizeof b, "<Go function %s>", func_of(self)->fn->qualname);
  return py.PyUnicode_FromString(b);
}
static PyObject *func_attr(PyObject *self, void *which) {
  const ngp_func *fn = func_of(self)->fn;
  const char *s = NULL;
  switch ((intptr_t)which) {
  case 0: s = fn->name; break;
  case 1: s = fn->qualname; break;
  case 2: s = fn->doc; break;
  case 3: s = fn->textsig; break;
  case 4: py.Py_IncRef(mod_names[fn->mod]); return mod_names[fn->mod];
  }
  if (s) return py.PyUnicode_FromString(s);
  py.Py_IncRef(Py_None);
  return Py_None;
}
// Makes inspect.iscoroutinefunction() recognize //py:async functions.
static PyObject *func_marker(PyObject *self, void *arg) {
  (void)arg;
  if (func_of(self)->fn->flags & F_ASYNC) {
    PyObject *m = import_attr("inspect", "_is_coroutine_marker");
    if (m) return m;
    py.PyErr_Clear();
    return import_attr("inspect", "_is_coroutine_mark");  // its name in some versions
  }
  raisef(PyExc_AttributeError, "_is_coroutine_marker");
  return NULL;
}
static PyGetSetDef func_getset[] = {
  {"_is_coroutine_marker", func_marker, NULL, NULL, NULL},
  {"__name__", func_attr, NULL, NULL, (void *)0},
  {"__qualname__", func_attr, NULL, NULL, (void *)1},
  {"__doc__", func_attr, NULL, NULL, (void *)2},
  {"__text_signature__", func_attr, NULL, NULL, (void *)3},
  {"__module__", func_attr, NULL, NULL, (void *)4},
  {0},
};
static PyMemberDef func_members[] = {
  {"__vectorcalloffset__", 19 /* Py_T_PYSSIZET */, 0 /* set at import */, 1 /* READONLY */, NULL},
  {0},
};

// ------------------------------------------------------------------ iterators

static PyObject *new_iter(const ngp_type *elem, uint64_t handle) {
  PyObject *o = py.PyType_GenericAlloc(iter_type, 0);
  if (!o) { ngp_iter_close(handle); return NULL; }
  iter_data *d = iter_of(o);
  d->handle = handle;
  d->elem = elem;
  return o;
}
static void iter_dealloc(PyObject *o) {
  uint64_t h = iter_of(o)->handle;
  if (h && !forked) ngp_iter_close(h);
  free_object(o);
}
static PyObject *iter_self(PyObject *o) { py.Py_IncRef(o); return o; }
static PyObject *iter_next(PyObject *o) {
  encoder e;
  iter_data *d = iter_of(o);
  if (!d->handle) return gone("iterator");
  drain_pending();
  enc_init(&e, 0);
  put(&e, d->handle);
  return invoke(-1, &e, 0, d->elem, NULL, -1);
}

// --------------------------------------------------------------------- fields

static PyObject *field_get(PyObject *self, void *closure) {
  const ngp_field *fd = closure;
  encoder e;
  uint64_t h = handle_of(self);
  if (!h) return NULL;
  enc_init(&e, 0);
  put(&e, h);
  return invoke(fd->get, &e, 1, fd->type, NULL, -1);
}
static int field_set(PyObject *self, PyObject *value, void *closure) {
  const ngp_field *fd = closure;
  encoder e;
  uint64_t h = handle_of(self);
  if (!h) return -1;
  if (!value) return raisef(PyExc_AttributeError, "cannot delete field '%s'", fd->name);
  enc_init(&e, 0);
  if (put(&e, h) || enc(&e, fd->type, value)) {
    ngp_func f = {.qualname = ngp_classes[fd->cls].name};
    name_argument(&f, fd->name);
    enc_free(&e, 0);
    return -1;
  }
  PyObject *r = invoke(fd->set, &e, 1, NULL, NULL, -1);
  xdecref(r);
  return r ? 0 : -1;
}

// --------------------------------------------------------- Go calling Python

static char *describe(PyObject *exc) {
  char name[128];
  PyObject *s = py.PyObject_Str(exc);
  const char *u = s ? py.PyUnicode_AsUTF8AndSize(s, NULL) : NULL;
  if (!u) { py.PyErr_Clear(); u = "?"; }
  type_name(exc, name, sizeof name);
  size_t n = strlen(name) + strlen(u) + 3;
  char *m = malloc(n);
  if (m) snprintf(m, n, *u ? "%s: %s" : "%s", name, u);
  xdecref(s);
  return m;
}

// Attaches to Python for one callback. On failure r holds the error.
static int ret_begin(ngp_ret *r, int *gil) {
  static const char msg[] = "Python callback called after interpreter shutdown or fork";
  memset(r, 0, sizeof *r);
  r->errcls = -1;
  if (enter(gil)) return 1;
  r->failed = in_call ? 1 : 2;
  if ((r->msg = malloc(sizeof msg))) memcpy(r->msg, msg, sizeof msg);
  return 0;
}
static void ret_value(ngp_ret *r, encoder *e) {
  r->buf = e->p != e->sbuf ? e->p : malloc(e->len + 1);
  if (e->p == e->sbuf && r->buf) memcpy(r->buf, e->p, e->len);
  r->nkept = e->nk;
  r->kept = e->k != e->sk ? (void *)e->k : malloc(sizeof(kept) * (e->nk + 1));
  if (e->k == e->sk && r->kept) memcpy(r->kept, e->k, sizeof(kept) * e->nk);
  if (!r->buf || !r->kept) abort();
}
static void ret_error(ngp_ret *r) {
  r->failed = 1;
  r->exc = py.PyErr_GetRaisedException();
  if (!r->exc) return;
  r->msg = describe(r->exc);
  for (int i = 0; i < NGP_NEXCS && r->errcls < 0; i++)
    if (py.PyErr_GivenExceptionMatches(r->exc, excs[i])) r->errcls = i;
  PyObject *std[] = {PyExc_FileNotFoundError, PyExc_FileExistsError, PyExc_PermissionError, PyExc_TimeoutError};
  for (int i = 0; i < 4 && !r->builtin; i++)
    if (py.PyErr_GivenExceptionMatches(r->exc, std[i])) r->builtin = NGP_NOTEXIST + i;
}

// Encodes the result of a callback. Returns -1 with an exception set.
static int ret_encode(ngp_ret *r, const ngp_type *t, PyObject *res) {
  encoder e;
  if (!t) return 0;
  enc_init(&e, 1);  // depth 1: hold everything until Go has read it
  if (enc(&e, t, res)) { enc_free(&e, 0); return -1; }
  ret_value(r, &e);
  return 0;
}

// The type of what (*py.Object).Await returns; its callback number is -1.
static const ngp_type any_object = {.kind = K_OBJECT};

static int awaitable(PyObject *o) { return !!py.PyType_GetSlot(type_of(o), 77 /* Py_am_await */); }

// Runs an awaitable on the event loop. Go waits for ngp_deliver without the GIL.
static int submit(ngp_ret *r, PyObject *loop, int32_t cb, PyObject *o) {
  static uint64_t last;
  const char *err = !loop ? "a Python callback returned an awaitable, but no event loop was running when Go got the callback; "
                            "pass it to Go from inside an async function" : NULL;
  if (loop && in_call && call_seq) {
    PyObject *t = py.PyObject_GetAttrString(loop, "thread");
    if (!t) return -1;
    if (py.PyLong_AsUnsignedLongLong(t) == (uint64_t)(uintptr_t)call_seq)
      err = "an async callback cannot run, because its event loop is waiting for this very call to Go; "
            "mark the Go function //py:async, or call it with asyncio.to_thread";
    py.Py_DecRef(t);
  }
  if (err) {
    PyObject *c = py.PyObject_GetAttrString(o, "close");  // no "never awaited" warning
    xdecref(c ? call0(c) : NULL);
    xdecref(c);
    py.PyErr_Clear();
    return raisef(PyExc_RuntimeError, "%s", err);
  }
  uint64_t id = __atomic_add_fetch(&last, 1, __ATOMIC_RELAXED);
  PyObject *m = py.PyObject_GetAttrString(loop, "submit");
  PyObject *a[3] = {py.PyLong_FromUnsignedLongLong(id), py.PyLong_FromLongLong(cb), o};
  PyObject *res = m && a[0] && a[1] ? py.PyObject_Vectorcall(m, a, 3, NULL) : NULL;
  xdecref(m); xdecref(a[0]); xdecref(a[1]);
  if (!res) return -1;
  py.Py_DecRef(res);
  r->failed = 3;
  r->wait = id;
  return 0;
}

// _finish(id, callback, value, exception, cancelled), called on the event loop.
static PyObject *async_finish(PyObject *self, PyObject *const *args, Py_ssize_t nargs) {
  (void)self;
  if (nargs != 5) { raisef(PyExc_TypeError, "_finish"); return NULL; }
  ngp_ret r = {.errcls = -1};
  int ov, cb = (int)py.PyLong_AsLongLongAndOverflow(args[1], &ov);
  if (args[3] != Py_None) {
    py.Py_IncRef(args[3]);
    py.PyErr_SetRaisedException(args[3]);
    ret_error(&r);
    if (args[4] == Py_True) r.builtin = NGP_CANCELED;
  } else if (ret_encode(&r, cb < 0 ? &any_object : ngp_cbs[cb].ret, args[2])) {
    ret_error(&r);
  }
  ngp_deliver(py.PyLong_AsUnsignedLongLong(args[0]), &r);
  py.Py_IncRef(Py_None);
  return Py_None;
}

// Calls loop.method(id) for a waiting goroutine. -2: Python is shutting down.
int64_t ngp_loop_call(void *loop, const char *method, uint64_t id) {
  int gil, ov;
  int64_t rc = 0;
  if (!enter(&gil)) return -2;
  PyObject *m = py.PyObject_GetAttrString(loop, method), *a = py.PyLong_FromUnsignedLongLong(id);
  PyObject *r = m && a ? call1(m, a) : NULL;
  if (r && r != Py_None) rc = py.PyLong_AsLongLongAndOverflow(r, &ov);
  py.PyErr_Clear();
  xdecref(m); xdecref(a); xdecref(r);
  leave(gil);
  return rc;
}

// _start(function or iterator, done, args, kwargs) -> number for _cancel
static PyObject *async_start(PyObject *self, PyObject *const *args, Py_ssize_t nargs) {
  (void)self;
  if (nargs != 4) { raisef(PyExc_TypeError, "_start"); return NULL; }
  if (type_of(args[0]) == iter_type) {
    encoder e;
    iter_data *d = iter_of(args[0]);
    if (!d->handle) return gone("iterator");
    enc_init(&e, 0);
    put(&e, d->handle);
    return start_async(-1, &e, d->elem, args[1], args[0]);
  }
  PyObject *owner = py.PyTuple_New(2);
  if (!owner) return NULL;
  for (int i = 0; i < 2; i++) { py.Py_IncRef(args[2 + i]); py.PyTuple_SetItem(owner, i, args[2 + i]); }
  async_done = args[1];
  async_owner = owner;
  PyObject *r = py.PyVectorcall_Call(args[0], args[2], args[3]);
  async_done = async_owner = NULL;
  py.Py_DecRef(owner);
  return r;
}
static PyObject *async_cancel(PyObject *self, PyObject *id) {
  (void)self;
  ngp_cancel(py.PyLong_AsUnsignedLongLong(id));
  py.Py_IncRef(Py_None);
  return Py_None;
}
// _thread() identifies the calling thread for _blocked().
static PyObject *async_thread(PyObject *self, PyObject *arg) {
  (void)self; (void)arg;
  if (!call_seq) {
    if (!(call_seq = malloc(sizeof *call_seq))) return py.PyErr_NoMemory();
    *call_seq = in_call > 0;
  }
  return py.PyLong_FromUnsignedLongLong((uint64_t)(uintptr_t)call_seq);
}
// _blocked(thread): an odd number that identifies the call to Go it is in, or 0
static PyObject *async_blocked(PyObject *self, PyObject *thread) {
  (void)self;
  uint64_t s = __atomic_load_n((uint64_t *)(uintptr_t)py.PyLong_AsUnsignedLongLong(thread), __ATOMIC_RELAXED);
  return py.PyLong_FromUnsignedLongLong(s & 1 ? s : 0);
}

void ngp_callback(void *target, void *loop, int32_t id, const uint8_t *in, ngp_ret *r) {
  const ngp_cb *cb = &ngp_cbs[id];
  PyObject *args[MAX_PARAMS + 1], *fn = target, *res = NULL;
  int n = 0;
  int gil;
  if (!ret_begin(r, &gil)) return;
  while (n < cb->nparams && (args[n + 1] = dec(cb->params[n], &in))) n++;
  if (n == cb->nparams) {
    if (cb->method) fn = py.PyObject_GetAttrString(target, cb->method);
    if (fn) res = py.PyObject_Vectorcall(fn, args + 1, (size_t)n | (size_t)1 << (8 * sizeof(size_t) - 1), NULL);
    if (fn && cb->method) py.Py_DecRef(fn);
  }
  for (int i = 0; i < n; i++) py.Py_DecRef(args[i + 1]);
  if (res && (awaitable(res) ? submit(r, loop, id, res) : ret_encode(r, cb->ret, res))) {
    py.Py_DecRef(res);
    res = NULL;
  }
  if (res) py.Py_DecRef(res);
  else ret_error(r);
  leave(gil);
}

// Operations of *py.Object; keep in sync with py/bridge.go. The arguments are
// a count followed by that many dynamically typed values.
void ngp_object(void *target, void *loop, int32_t op, const char *name, const uint8_t *in, ngp_ret *r) {
  enum { CALL, GETATTR, SETATTR, VALUE, STR, IMPORT, AWAIT };
  int64_t n = 0, nargs = (int64_t)get(&in);
  int gil, rc = -1;
  if (!ret_begin(r, &gil)) return;
  PyObject *res = NULL, **args = malloc(sizeof(PyObject *) * (size_t)(nargs + 1));
  encoder e;
  enc_init(&e, 1);
  if (!args) abort();
  while (n < nargs && (args[n + 1] = dec_any(&in))) n++;
  if (n == nargs) switch (op) {
    case CALL: {
      PyObject *fn = *name ? py.PyObject_GetAttrString(target, name) : target;
      if (fn) res = py.PyObject_Vectorcall(fn, args + 1, (size_t)n | (size_t)1 << (8 * sizeof(size_t) - 1), NULL);
      if (*name) xdecref(fn);
      break;
    }
    case GETATTR: res = py.PyObject_GetAttrString(target, name); break;
    case SETATTR: rc = py.PyObject_SetAttrString(target, name, args[1]); break;
    case VALUE: rc = enc_any(&e, target); break;
    case STR: {
      PyObject *s = py.PyObject_Str(target);
      rc = s ? enc_str(&e, s) || keep(&e, s, 0) : -1;
      if (rc) xdecref(s);
      break;
    }
    case IMPORT: res = py.PyImport_ImportModule(name); break;
    case AWAIT:
      if (awaitable(target)) rc = submit(r, loop, -1, target);
      else raisef(PyExc_TypeError, "the object cannot be awaited");
  }
  if (res) {  // the reference goes to Go
    rc = put(&e, res == Py_None ? 0 : (uint64_t)(uintptr_t)res);
    if (res == Py_None) py.Py_DecRef(res);
    else rc |= put(&e, 0);  // Go adds the event loop
  }
  if (rc) { ret_error(r); enc_free(&e, 0); }
  else if (op == AWAIT) enc_free(&e, 0);
  else ret_value(r, &e);
  for (int64_t i = 0; i < n; i++) py.Py_DecRef(args[i + 1]);
  free(args);
  leave(gil);
}

void ngp_ret_free(ngp_ret *r) {
  kept *k = r->kept;
  for (int i = 0; i < r->nkept; i++)
    if (k[i].kind != 2) defer_release(k[i].p, k[i].kind);
  free(k);
  free(r->buf);
  free(r->msg);
}

// Lets Ctrl-C interrupt a blocked Go call. Returns an owned exception or NULL.
void *ngp_check_signals(void) {
  PyObject *exc = NULL;
  int gil;
  if (!enter(&gil)) return NULL;
  if (py.PyErr_CheckSignals()) exc = py.PyErr_GetRaisedException();
  leave(gil);
  return exc;
}

// ------------------------------------------------- cross-heap cycle collector

// Finds Python objects that only Go keeps alive, so that Go's garbage collector
// can decide about cycles through both heaps. See doc/gc.md. Runs with the
// GIL held from start to end and calls no Python code before drain_pending.
// Any doubt counts as "referenced from elsewhere", which keeps the object.

typedef struct {
  PyObject *o;
  int64_t found;  // references seen from other nodes and from Go
  uint8_t walk;   // has references to follow
  uint8_t live;   // reachable from something other than Go
  uint8_t useful; // leads to a wrapper of a Go value
} gc_node;
static struct {
  gc_node *n;
  int64_t *tab, *from, *to;  // tab: open-addressing hash table of node numbers
  int64_t len, cap, tabcap, nedges, ecap, cur;
} G;
static int64_t gc_threshold = 1000;

static void *mem(void *p, int64_t n) {
  if (!(p = realloc(p, (size_t)(n ? n : 1)))) abort();  // as Go does
  return p;
}
static int64_t *gc_find(PyObject *o) {
  uint64_t h = ((uint64_t)(uintptr_t)o >> 4) * 0x9E3779B97F4A7C15ull;
  for (int64_t i = (int64_t)(h >> 20) & (G.tabcap - 1);; i = (i + 1) & (G.tabcap - 1))
    if (G.tab[i] < 0 || G.n[G.tab[i]].o == o) return &G.tab[i];
}
// The Go handle inside a wrapper object, or NULL for other objects.
static uint64_t *handle_slot(PyObject *o) {
  PyObject *t = type_of(o);
  if (t == func_type) return &func_of(o)->handle;
  if (t == iter_type) return &iter_of(o)->handle;
  return py.PyType_IsSubtype(t, obj_type) ? &obj_of(o)->handle : NULL;
}
static int64_t gc_add(PyObject *o) {  // -1: cannot lead anywhere
  int64_t *s = gc_find(o), i = *s;
  if (i >= 0) return i;
  PyObject *t = type_of(o);
  int walk = !!(py.PyType_GetFlags(t) & 1 << 14 /* HAVE_GC */);
  int (*is_gc)(PyObject *) = walk ? (int (*)(PyObject *))py.PyType_GetSlot(t, 61 /* Py_tp_is_gc */) : NULL;
  if (is_gc) walk = is_gc(o);
  if (!walk && !handle_slot(o)) return -1;
  // Types and modules are practically never garbage, and lead to everything.
  if (py.PyType_IsSubtype(t, type_type) || py.PyType_IsSubtype(t, module_type)) walk = 0;
  if (G.len == G.cap) G.n = mem(G.n, (int64_t)sizeof(gc_node) * (G.cap *= 2));
  G.n[i = *s = G.len++] = (gc_node){.o = o, .walk = (uint8_t)walk};
  if (G.len * 2 > G.tabcap) {
    G.tabcap *= 2;
    G.tab = mem(G.tab, 8 * G.tabcap);
    memset(G.tab, 0xff, 8 * (size_t)G.tabcap);
    for (int64_t j = 0; j < G.len; j++) *gc_find(G.n[j].o) = j;
  }
  return i;
}
static int gc_visit(PyObject *o, void *arg) {
  (void)arg;
  int64_t i = o ? gc_add(o) : -1;
  if (i < 0) return 0;
  G.n[i].found++;
  if (G.nedges == G.ecap) {
    G.ecap *= 2;
    G.from = mem(G.from, 8 * G.ecap);
    G.to = mem(G.to, 8 * G.ecap);
  }
  G.from[G.nedges] = G.cur;
  G.to[G.nedges++] = i;
  return 0;
}
static Py_ssize_t refcount(PyObject *o) {
  if (py.Py_REFCNT) return py.Py_REFCNT(o);
  return *(Py_ssize_t *)o;  // 3.12 and 3.13 with the GIL: fixed by the abi3 object header
}
// Extends `live` along the edges, or `useful` against them.
static void gc_spread(int back) {
  int64_t *a = back ? G.to : G.from, *b = back ? G.from : G.to, n = 0;
  int64_t *start = calloc((size_t)G.len + 2, 8), *adj = mem(NULL, 8 * G.nedges), *todo = mem(NULL, 8 * G.len);
  if (!start) abort();
#define FLAG(i) (*(back ? &G.n[i].useful : &G.n[i].live))
  for (int64_t i = 0; i < G.nedges; i++) start[a[i] + 2]++;
  for (int64_t i = 2; i < G.len + 2; i++) start[i] += start[i - 1];
  for (int64_t i = 0; i < G.nedges; i++) adj[start[a[i] + 1]++] = b[i];
  for (int64_t i = 0; i < G.len; i++) if (FLAG(i)) todo[n++] = i;
  while (n) {
    int64_t i = todo[--n];
    for (int64_t j = start[i]; j < start[i + 1]; j++)
      if (!FLAG(adj[j])) { FLAG(adj[j]) = 1; todo[n++] = adj[j]; }
  }
#undef FLAG
  free(start); free(adj); free(todo);
}

// Returns whether Go's garbage collector ran.
static int cross_collect(void) {
  int64_t nrefs, *node_of, *map, n = 0, m = 0;
  int run = 0;
  void **target = (void **)ngp_gc_refs(&nrefs);
  G.len = G.nedges = 0;
  G.cap = G.ecap = 1024;
  G.tabcap = 4096;
  G.n = mem(NULL, (int64_t)sizeof(gc_node) * G.cap);
  G.from = mem(NULL, 8 * G.ecap);
  G.to = mem(NULL, 8 * G.ecap);
  G.tab = mem(NULL, 8 * G.tabcap);
  memset(G.tab, 0xff, 8 * (size_t)G.tabcap);
  node_of = mem(NULL, 8 * nrefs);

  // Do not search the namespaces of imported modules either.
  PyObject *mods = py.PyDict_Values(py.PyImport_GetModuleDict());
  if (!mods) py.PyErr_Clear();
  for (Py_ssize_t i = 0, c = mods ? py.PyList_Size(mods) : 0; i < c; i++) {
    PyObject *mod = py.PyList_GetItem(mods, i);
    int64_t j = is_a(mod, module_type) ? gc_add(py.PyModule_GetDict(mod)) : -1;
    if (j >= 0) { G.n[j].walk = 0; G.n[j].live = 1; }
  }
  for (int64_t i = 0; i < nrefs; i++) {
    node_of[i] = gc_add(target[i]);
    if (node_of[i] >= 0) G.n[node_of[i]].found++;
  }
  for (int64_t i = 0; i < G.len; i++) {  // G.len grows meanwhile
    PyObject *o = G.n[i].o;
    int (*traverse)(PyObject *, int (*)(PyObject *, void *), void *) = !G.n[i].walk ? NULL :
        (int (*)(PyObject *, int (*)(PyObject *, void *), void *))py.PyType_GetSlot(type_of(o), 71 /* Py_tp_traverse */);
    G.cur = i;
    if (traverse) traverse(o, gc_visit, NULL);
  }
  for (int64_t i = 0; i < G.len; i++) if (refcount(G.n[i].o) != G.n[i].found) G.n[i].live = 1;
  gc_spread(0);

  for (int64_t i = 0; i < nrefs; i++) run |= node_of[i] >= 0 && !G.n[node_of[i]].live;
  if (run) {
    for (int64_t i = 0; i < G.len; i++) {
      uint64_t *h = G.n[i].live ? NULL : handle_slot(G.n[i].o);
      G.n[i].useful = h && *h;
    }
    gc_spread(1);
    map = mem(NULL, 8 * G.len);
    uint64_t *handle = mem(NULL, 8 * G.len);
    for (int64_t i = 0; i < G.len; i++) {
      map[i] = G.n[i].live || !G.n[i].useful ? -1 : n;
      if (map[i] < 0) continue;
      uint64_t *h = handle_slot(G.n[i].o);
      handle[n++] = h ? *h : 0;
    }
    for (int64_t i = 0; i < G.nedges; i++) {
      int64_t a = map[G.from[i]], b = map[G.to[i]];
      if (a >= 0 && b >= 0) { G.from[m] = a; G.to[m++] = b; }
    }
    for (int64_t i = 0; i < nrefs; i++) if (node_of[i] >= 0) node_of[i] = map[node_of[i]];
    ngp_graph g = {n, m, G.from, G.to, handle, node_of};
    ngp_gc_run(&g);
    for (int64_t i = 0; i < G.len; i++) {
      uint64_t *h = map[i] < 0 || handle[map[i]] ? NULL : handle_slot(G.n[i].o);
      if (!h || !*h) continue;
      *h = 0;
      if (is_obj(G.n[i].o)) obj_of(G.n[i].o)->cls = -1;
    }
    free(map); free(handle);
  }
  free(target); free(node_of); free(G.n); free(G.tab); free(G.from); free(G.to);
  xdecref(mods);
  drain_pending();  // frees what died
  return run;
}

// Called by Python's garbage collector, through gc.callbacks.
static PyObject *gc_hook(PyObject *self, PyObject *const *args, Py_ssize_t nargs) {
  static int busy;
  (void)self;
  const char *phase = nargs == 2 ? py.PyUnicode_AsUTF8AndSize(args[0], NULL) : NULL;
  PyObject *gen = nargs == 2 ? py.PyDict_GetItemString(args[1], "generation") : NULL;
  int ov;
  if (phase && gen && !strcmp(phase, "stop") && !unusable()) {
    int full = py.PyLong_AsLongLongAndOverflow(gen, &ov) == 2;
    int64_t refs = ngp_ref_count();
    if (refs && (full || refs >= __atomic_load_n(&gc_threshold, __ATOMIC_RELAXED))) {
      drain_pending();
      int ran = 0;
      if (!free_threaded && !busy) {
        busy = 1;
        ran = cross_collect();
        busy = 0;
      }
      // Many references to small Go objects do not make Go's collector run.
      if (!ran && (free_threaded || refs >= gc_threshold)) ngp_gc_kick();
      __atomic_store_n(&gc_threshold, refs * 2 > 1000 ? refs * 2 : 1000, __ATOMIC_RELAXED);
    }
  }
  py.PyErr_Clear();
  py.Py_IncRef(Py_None);
  return Py_None;
}

// ---------------------------------------------------------------- module setup

static PyObject *at_shutdown(PyObject *self, PyObject *arg) {
  (void)self; (void)arg;
  __atomic_store_n(&finalizing, 1, __ATOMIC_SEQ_CST);
  // Python kills or freezes threads that want the GIL once it shuts down, so
  // let goroutines that are inside Python get out first.
  void *ts = py.PyEval_SaveThread();
  for (int i = 0; i < 2000 && __atomic_load_n(&ngp_attached, __ATOMIC_SEQ_CST); i++) {
#ifdef _WIN32
    Sleep(1);
#else
    usleep(1000);
#endif
  }
  py.PyEval_RestoreThread(ts);
  py.Py_IncRef(Py_None);
  return Py_None;
}
static PyObject *live_handles(PyObject *self, PyObject *arg) {
  (void)self; (void)arg;
  return py.PyLong_FromLongLong(ngp_live());
}
static PyMethodDef mod_methods[] = {
  {"_nanogopy_live", live_handles, 4 /* METH_NOARGS */, "Number of Go objects currently held by Python."},
  {"_nanogopy_exit", at_shutdown, 4, NULL},
  {"_nanogopy_start", (PyCFunction)(void *)async_start, 0x80, NULL},
  {"_nanogopy_finish", (PyCFunction)(void *)async_finish, 0x80, NULL},
  {"_nanogopy_cancel", async_cancel, 8 /* METH_O */, NULL},
  {"_nanogopy_blocked", async_blocked, 8, NULL},
  {"_nanogopy_thread", async_thread, 4, NULL},
  {"_nanogopy_gc", (PyCFunction)(void *)gc_hook, 0x80 /* METH_FASTCALL */, NULL},
  {0},
};

static PyObject *make_type(const char *mod, const char *name, int size, unsigned flags, PyType_Slot *slots, PyObject *bases) {
  char full[512];
  snprintf(full, sizeof full, "%s.%s", mod, name);
  PyType_Spec spec = {full, size, 0, flags, slots};
  return py.PyType_FromSpecWithBases(&spec, bases);
}
#define F(p) ((void *)(uintptr_t)(p))
#define CHECK(x) do { if (!(x)) return -1; } while (0)

static const char *str_of(PyObject *s) { return py.PyUnicode_AsUTF8AndSize(s, NULL); }

static int init_types(PyObject *literal) {
  const char *top = str_of(mod_names[0]);
  CHECK(top);
  PyType_Slot obj_slots[] = {
    {52, F(obj_dealloc)}, {67, F(obj_richcompare)}, {59, F(obj_hash)},
    {56, "Base of all types implemented in Go."}, {0, NULL}};
  CHECK(obj_type = make_type(top, "GoObject", -(int)sizeof(obj_data), 1 << 10 /* BASETYPE */, obj_slots, NULL));
  PyObject *probe = py.PyType_GenericAlloc(obj_type, 0);
  CHECK(probe);
  obj_offset = (char *)py.PyObject_GetTypeData(probe, obj_type) - (char *)probe;
  py.Py_DecRef(probe);

  // Python 3.12 and 3.13 ignore Py_RELATIVE_OFFSET on this member, so give the
  // absolute offset. It equals obj_offset: both types extend `object` directly.
  func_members[0].offset = obj_offset + (Py_ssize_t)offsetof(func_data, vectorcall);
  PyType_Slot func_slots[] = {
    {52, F(func_dealloc)}, {54, F(func_get)}, {66, F(func_repr)}, {50, F(py.PyVectorcall_Call)},
    {73, func_getset}, {72, func_members}, {0, NULL}};
  CHECK(func_type = make_type(top, "GoFunction", -(int)sizeof(func_data),
                              1 << 7 | 1 << 11 | 1 << 17 /* NO_INSTANTIATION | VECTORCALL | METHOD_DESCRIPTOR */, func_slots, NULL));
  PyType_Slot iter_slots[] = {{52, F(iter_dealloc)}, {62, F(iter_self)}, {63, F(iter_next)}, {0, NULL}};
  CHECK(iter_type = make_type(top, "GoIterator", -(int)sizeof(iter_data), 1 << 7, iter_slots, NULL));

  for (int i = 0; i < NGP_NCLASSES; i++) {
    const ngp_class *c = &ngp_classes[i];
    PyGetSetDef *gs = calloc(c->nfields + 1, sizeof *gs);  // referenced by the type forever
    CHECK(gs);
    for (int j = 0; j < c->nfields; j++) {
      const ngp_field *f = &c->fields[j];
      gs[j] = (PyGetSetDef){f->name, field_get, f->set < 0 ? NULL : field_set, f->doc, (void *)f};
    }
    int nb = c->nbases ? c->nbases : 1;
    PyObject *bases = py.PyTuple_New(nb);
    CHECK(bases);
    for (int j = 0; j < nb; j++) {
      PyObject *b = c->nbases ? classes[c->bases[j]] : obj_type;
      py.Py_IncRef(b);
      py.PyTuple_SetItem(bases, j, b);
    }
    PyType_Slot slots[] = {{52, F(obj_dealloc)}, {73, gs}, {56, (void *)(c->doc ? c->doc : "")}, {0, NULL}};
    classes[i] = make_type(str_of(mod_names[c->mod]), c->name, 0, 1 << 10, slots, bases);
    py.Py_DecRef(bases);
    CHECK(classes[i]);
  }
  for (int i = 0; i < NGP_NFUNCS; i++) {
    ngp_func *fn = &ngp_funcs[i];
    for (int j = 0; j < fn->nparams; j++) {
      if (!fn->params[j].def) continue;
      if (!fn->defaults) CHECK(fn->defaults = calloc(fn->nparams, sizeof(PyObject *)));
      PyObject *s = py.PyUnicode_FromString(fn->params[j].def);
      fn->defaults[j] = s ? call1(literal, s) : NULL;
      xdecref(s);
      CHECK(fn->defaults[j]);
    }
    if (fn->cls < 0 || !(fn->flags & F_METHOD)) continue;
    PyObject *o = new_func(fn, 0);
    CHECK(o);
    int rc = py.PyObject_SetAttrString(classes[fn->cls], fn->name, o);
    py.Py_DecRef(o);
    CHECK(!rc);
    if (!strcmp(fn->name, "__eq__")) {
      // As for Python classes: custom equality without a hash is unhashable.
      int j = 0;
      while (j < NGP_NFUNCS && (ngp_funcs[j].cls != fn->cls || strcmp(ngp_funcs[j].name, "__hash__"))) j++;
      if (j == NGP_NFUNCS) CHECK(!py.PyObject_SetAttrString(classes[fn->cls], "__hash__", Py_None));
    }
  }
  return 0;
}

#include "ngp_py.h"  // made from ngp_errors.py and ngp_async.py

// Runs the parts of the runtime that are written in Python.
static int init_python(PyObject *module) {
  PyObject *known[] = {go_error, PyExc_FileNotFoundError, PyExc_FileExistsError, PyExc_PermissionError, PyExc_TimeoutError};
  PyObject *exec = import_attr("builtins", "exec"), *globals = py.PyDict_New(), *t = py.PyTuple_New(5);
  CHECK(exec && globals && t);
  for (int i = 0; i < 5; i++) { py.Py_IncRef(known[i]); py.PyTuple_SetItem(t, i, known[i]); }
  CHECK(!py.PyDict_SetItemString(globals, "KNOWN", t) && !py.PyDict_SetItemString(globals, "GoError", go_error) &&
        !py.PyDict_SetItemString(globals, "__name__", mod_names[0]));
  static const char *const helpers[] = {"start", "finish", "cancel", "blocked", "thread"};
  for (int i = 0; i < 5; i++) {
    char name[40];
    snprintf(name, sizeof name, "_nanogopy_%s", helpers[i]);
    PyObject *f = py.PyObject_GetAttrString(module, name);
    CHECK(f && !py.PyDict_SetItemString(globals, name + 9, f));
    py.Py_DecRef(f);
  }
  const char *const src[] = {ngp_errors_src, ngp_async_src};
  for (int i = 0; i < 2; i++) {
    PyObject *a[] = {py.PyUnicode_FromString(src[i]), globals}, *r = a[0] ? py.PyObject_Vectorcall(exec, a, 2, NULL) : NULL;
    CHECK(r);
    py.Py_DecRef(r); py.Py_DecRef(a[0]);
  }
  struct { const char *name; PyObject **to; } want[] = {
    {"go_errors", &go_errors}, {"launch", &async_launch}, {"GoAsyncIterator", &async_iter}, {"current", &async_current}};
  for (int i = 0; i < 4; i++) {
    CHECK(*want[i].to = py.PyDict_GetItemString(globals, want[i].name));
    py.Py_IncRef(*want[i].to);
  }
  py.Py_DecRef(t); py.Py_DecRef(exec); py.Py_DecRef(globals);
  return 0;
}

static int init_errors(void) {
  char name[512];
  const char *top = str_of(mod_names[0]);
  snprintf(name, sizeof name, "%s.GoError", top);
  CHECK(go_error = py.PyErr_NewExceptionWithDoc(name, "An error returned by Go code.", PyExc_RuntimeError, NULL));
  snprintf(name, sizeof name, "%s.GoPanic", top);
  CHECK(go_panic = py.PyErr_NewExceptionWithDoc(name, "A panic in Go code. The Go stack is in the 'stack' attribute.", go_error, NULL));
  for (int i = 0; i < NGP_NEXCS; i++) {
    snprintf(name, sizeof name, "%s.%s", str_of(mod_names[ngp_excs[i].mod]), ngp_excs[i].name);
    CHECK(excs[i] = py.PyErr_NewExceptionWithDoc(name, ngp_excs[i].doc, go_error, NULL));
  }
  return 0;
}

static int init_enums(PyObject *literal) {
  for (int i = 0; i < NGP_NENUMS; i++) {
    const ngp_enum *d = &ngp_enums[i];
    PyObject *base = import_attr("enum", d->base);
    PyObject *text = py.PyUnicode_FromString(d->members);
    PyObject *a[3] = {py.PyUnicode_FromString(d->name), text ? call1(literal, text) : NULL, mod_names[d->mod]};
    PyObject *kw = py.PyTuple_New(1), *k = py.PyUnicode_FromString("module");
    CHECK(base && a[0] && a[1] && kw && k);
    py.PyTuple_SetItem(kw, 0, k);
    CHECK(enums[i] = py.PyObject_Vectorcall(base, a, 2, kw));
    CHECK(enum_maps[i] = py.PyObject_GetAttrString(enums[i], "_value2member_map_"));
    if (d->doc) {
      PyObject *doc = py.PyUnicode_FromString(d->doc);
      CHECK(doc && !py.PyObject_SetAttrString(enums[i], "__doc__", doc));
      py.Py_DecRef(doc);
    }
    py.Py_DecRef(base); py.Py_DecRef(text); py.Py_DecRef(a[0]); py.Py_DecRef(a[1]); py.Py_DecRef(kw);
  }
  return 0;
}

static int init_runtime(PyObject *module) {
  PyObject *literal = import_attr("ast", "literal_eval");
  CHECK(literal);
  Py_True = py.PyBool_FromLong(1);
  Py_False = py.PyBool_FromLong(0);
  CHECK(not_implemented = import_attr("builtins", "NotImplemented"));
  CHECK(method_type = import_attr("types", "MethodType"));
  CHECK(dt_datetime = import_attr("datetime", "datetime"));
  CHECK(dt_timedelta = import_attr("datetime", "timedelta"));
  CHECK(dt_timezone = import_attr("datetime", "timezone"));
  CHECK(dt_utc = py.PyObject_GetAttrString(dt_timezone, "utc"));
  PyObject *a[8];
  a[0] = py.PyLong_FromLongLong(1970);
  for (int i = 1; i < 7; i++) a[i] = py.PyLong_FromLongLong(i < 3);
  a[7] = dt_utc;
  CHECK(dt_epoch = py.PyObject_Vectorcall(dt_datetime, a, 8, NULL));
  for (int i = 0; i < 7; i++) py.Py_DecRef(a[i]);

  CHECK(mod_names[0] = py.PyModule_GetNameObject(module));
  for (int i = 1; i < NGP_NMODS; i++) {
    char full[512];
    snprintf(full, sizeof full, "%s.%s", str_of(mod_names[0]), ngp_mods[i].name);
    CHECK(mod_names[i] = py.PyUnicode_FromString(full));
  }
  CHECK(!init_errors() && !init_types(literal) && !init_enums(literal));
  py.Py_DecRef(literal);

  CHECK(!py.PyModule_AddFunctions(module, mod_methods) && !init_python(module));
  PyObject *reg = import_attr("atexit", "register"), *fn = py.PyObject_GetAttrString(module, "_nanogopy_exit");
  PyObject *r = reg && fn ? call1(reg, fn) : NULL;
  xdecref(reg); xdecref(fn);
  CHECK(r);
  py.Py_DecRef(r);
  PyObject *cbs = import_attr("gc", "callbacks"), *hook = py.PyObject_GetAttrString(module, "_nanogopy_gc");
  CHECK(cbs && hook && !py.PyList_Append(cbs, hook));
  py.Py_DecRef(cbs); py.Py_DecRef(hook);
#ifndef _WIN32
  pthread_atfork(NULL, NULL, after_fork_child);
#endif
  return 0;
}

static int add(PyObject **mods, int mod, const char *name, PyObject *o) {
  return o ? py.PyModule_AddObjectRef(mods[mod], name, o) : -1;
}

static int module_exec(PyObject *module) {
  static int ready;  // -1 after a failure
  PyObject *mods[NGP_NMODS] = {module};
  if (ready < 0) return raisef(PyExc_ImportError, "%s failed to initialize earlier", NGP_NAME);
  if (!ready) {
    ready = -1;
    CHECK(!init_runtime(module));
    ready = 1;
  } else {
    CHECK(!py.PyModule_AddFunctions(module, mod_methods));
  }
  for (int i = 0; i < NGP_NMODS; i++) {
    if (i) {
      CHECK(mods[i] = py.PyModule_New(str_of(mod_names[i])));
      CHECK(!py.PyDict_SetItemString(py.PyImport_GetModuleDict(), str_of(mod_names[i]), mods[i]));
      CHECK(!add(mods, 0, ngp_mods[i].name, mods[i]));
    }
    if (ngp_mods[i].doc) {
      PyObject *doc = py.PyUnicode_FromString(ngp_mods[i].doc);
      CHECK(!add(mods, i, "__doc__", doc));
      py.Py_DecRef(doc);
    }
  }
  CHECK(!add(mods, 0, "GoError", go_error) && !add(mods, 0, "GoPanic", go_panic) &&
        !add(mods, 0, "go_errors", go_errors));
  for (int i = 0; i < NGP_NEXCS; i++) CHECK(!add(mods, ngp_excs[i].mod, ngp_excs[i].name, excs[i]));
  for (int i = 0; i < NGP_NCLASSES; i++) CHECK(!add(mods, ngp_classes[i].mod, ngp_classes[i].name, classes[i]));
  for (int i = 0; i < NGP_NENUMS; i++) CHECK(!add(mods, ngp_enums[i].mod, ngp_enums[i].name, enums[i]));
  PyObject *literal = import_attr("ast", "literal_eval");
  CHECK(literal);
  for (int i = 0; i < NGP_NCONSTS; i++) {
    PyObject *s = py.PyUnicode_FromString(ngp_consts[i].literal), *v = s ? call1(literal, s) : NULL;
    CHECK(!add(mods, ngp_consts[i].mod, ngp_consts[i].name, v));
    py.Py_DecRef(s); py.Py_DecRef(v);
  }
  py.Py_DecRef(literal);
  for (int i = 0; i < NGP_NFUNCS; i++) {
    if (ngp_funcs[i].flags & (F_METHOD | F_CLOSURE)) continue;
    PyObject *o = new_func(&ngp_funcs[i], 0);
    CHECK(!add(mods, ngp_funcs[i].mod, ngp_funcs[i].name, o));
    py.Py_DecRef(o);
  }
  for (int i = 1; i < NGP_NMODS; i++) py.Py_DecRef(mods[i]);
  return 0;
}

// ---------------------------------------------------------------- entry points

// Python 3.12 - 3.14, GIL builds only. The object header is 16 bytes there;
// this is the one place that relies on it, as every abi3 extension does.
void *ngp_pyinit(void) {
  static PyType_Slot slots[4];
  static struct {
    intptr_t refcnt; void *type; void *init; Py_ssize_t index; void *copy;
    const char *name, *doc; Py_ssize_t size; void *methods; PyType_Slot *slots; void *traverse, *clear, *free;
  } def = {.refcnt = 1, .name = NGP_NAME, .slots = slots};
  if (load_api()) return NULL;
  if (strstr(py.Py_GetVersion(), "free-threading")) {
    raisef(PyExc_ImportError, "%s: free-threaded Python is supported from version 3.15", NGP_NAME);
    return NULL;
  }
  int n = 0;
  slots[n++] = (PyType_Slot){2 /* Py_mod_exec */, F(module_exec)};
  slots[n++] = (PyType_Slot){3 /* Py_mod_multiple_interpreters */, NULL /* not supported */};
  if (py_version >= 0x030D0000) slots[n++] = (PyType_Slot){4 /* Py_mod_gil */, (void *)1 /* not used */};
  slots[n] = (PyType_Slot){0, NULL};
  return py.PyModuleDef_Init(&def);
}

// Python 3.15+, with or without the GIL (PEP 793, PEP 803).
typedef struct { uint16_t id, flags; uint32_t reserved; void *value; } PySlot;
static struct { uint8_t major, minor; uint16_t flags; uint32_t build, abi; } abi_info = {
  1, 0, 1 | 2 | 4 /* stable, GIL and free-threaded */, 0x030F00F0, 0x030F0000};

void *ngp_pymodexport(void) {
  static PySlot slots[6];
  if (load_api()) return NULL;
  free_threaded = !!strstr(py.Py_GetVersion(), "free-threading");
  slots[0] = (PySlot){109 /* Py_mod_abi */, 2 /* static */, 0, &abi_info};
  slots[1] = (PySlot){100 /* Py_mod_name */, 2, 0, NGP_NAME};
  slots[2] = (PySlot){85 /* Py_mod_exec */, 0, 0, F(module_exec)};
  slots[3] = (PySlot){86 /* Py_mod_multiple_interpreters */, 4 /* intptr */, 0, NULL};
  slots[4] = (PySlot){87 /* Py_mod_gil */, 4, 0, (void *)1};
  return slots;
}
#define NGP_CAT_(a, b) a##b
#define NGP_CAT(a, b) NGP_CAT_(a, b)
NGP_EXPORT void *NGP_CAT(PyInit_, NGP_IDENT)(void) { return ngp_pyinit(); }
NGP_EXPORT void *NGP_CAT(PyModExport_, NGP_IDENT)(void) { return ngp_pymodexport(); }
