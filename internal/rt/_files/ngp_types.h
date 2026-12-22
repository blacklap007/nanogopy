// Descriptor records filled in by the generator (ngp_gen.h) and the subset of
// CPython's stable-ABI structs we need. PyObject is always opaque.
#include "ngp.h"
typedef struct _object PyObject;
typedef intptr_t Py_ssize_t;
typedef PyObject *(*PyCFunction)(PyObject *, PyObject *);
typedef PyObject *(*vectorcallfunc)(PyObject *, PyObject *const *, size_t, PyObject *);
typedef struct { const char *ml_name; PyCFunction ml_meth; int ml_flags; const char *ml_doc; } PyMethodDef;
typedef struct { const char *name; int type; Py_ssize_t offset; int flags; const char *doc; } PyMemberDef;
typedef struct {
  const char *name;
  PyObject *(*get)(PyObject *, void *);
  int (*set)(PyObject *, PyObject *, void *);
  const char *doc;
  void *closure;
} PyGetSetDef;
typedef struct { int slot; void *pfunc; } PyType_Slot;
typedef struct { const char *name; int basicsize; int itemsize; unsigned int flags; PyType_Slot *slots; } PyType_Spec;
typedef struct {
  void *buf; PyObject *obj; Py_ssize_t len; Py_ssize_t itemsize; int readonly; int ndim;
  char *format; Py_ssize_t *shape; Py_ssize_t *strides; Py_ssize_t *suboffsets; void *internal;
} Py_buffer;

enum {
  K_BOOL, K_INT, K_UINT, K_FLOAT, K_COMPLEX, K_STR, K_BYTES, K_SLICE, K_ARRAY, K_MAP,
  K_CLASS, K_IFACE, K_ENUM, K_FUNC, K_ITER, K_TIME, K_DURATION, K_ANY, K_OPT, K_TUPLE,
  K_MEMVIEW, K_BORROW, K_INOUT, K_OBJECT
};
typedef struct ngp_type ngp_type;
typedef struct ngp_func ngp_func;
struct ngp_type {
  uint8_t kind;
  uint8_t size;                 // numeric element width in bytes
  uint8_t nilable;              // K_CLASS: None allowed
  int32_t idx;                  // class or enum index
  int64_t len;                  // K_ARRAY length
  const ngp_type *elem, *key;
  const ngp_type *const *items; // K_TUPLE
  int32_t nitems;
  ngp_func *fn;                 // K_FUNC returned from Go
};
typedef struct { const char *name; const ngp_type *type; const char *def; } ngp_param;
enum { F_METHOD = 1, F_CTOR = 2, F_VARARGS = 4, F_HOLD_GIL = 8, F_FIELDS = 16, F_CLOSURE = 32, F_BINARY = 64, F_ASYNC = 128, F_ASYNC_ITER = 256 };
struct ngp_func {
  const char *name, *qualname, *doc, *textsig;
  int32_t thunk, cls, mod, flags, nparams;
  const ngp_param *params;
  const ngp_type *ret;          // NULL: returns None
  PyObject **defaults;          // filled at import
};
typedef struct { const char *name, *doc; int32_t get, set, cls; /* set is -1 if read-only */ const ngp_type *type; } ngp_field;
typedef struct {
  const char *name, *doc;
  int32_t mod, nfields, nbases;
  const ngp_field *fields;
  const int32_t *bases;         // interface classes this type implements
  const char *const *duck;      // interface: methods a Python object must have
} ngp_class;
typedef struct { const char *name, *base, *members, *doc; int32_t mod; } ngp_enum;
typedef struct { const char *name, *literal; int32_t mod; } ngp_const;
typedef struct { const char *name, *doc; int32_t mod; } ngp_exc;
typedef struct { const char *name, *doc; } ngp_mod;  // entry 0 is the top-level module
typedef struct { const char *method; const ngp_type *const *params; int32_t nparams; const ngp_type *ret; } ngp_cb;
