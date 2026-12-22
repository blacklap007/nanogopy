// Every CPython symbol the runtime uses. X(return, name, args, added).
// `added` is the stable-ABI version that introduced the function; a unit test
// checks this table against CPython's Misc/stable_abi.toml.
// Functions newer than 3.12 are optional (NULL when missing).
#define NGP_FUNCS(X) \
  X(void, Py_IncRef, (PyObject *), 2) \
  X(void, Py_DecRef, (PyObject *), 2) \
  X(PyObject *, Py_TYPE, (PyObject *), 14) \
  X(const char *, Py_GetVersion, (void), 2) \
  X(PyObject *, PyObject_Type, (PyObject *), 2) \
  X(void *, PyObject_GetTypeData, (PyObject *, PyObject *), 12) \
  X(PyObject *, PyObject_GetAttrString, (PyObject *, const char *), 2) \
  X(int, PyObject_SetAttrString, (PyObject *, const char *, PyObject *), 2) \
  X(PyObject *, PyObject_Vectorcall, (PyObject *, PyObject *const *, size_t, PyObject *), 12) \
  X(PyObject *, PyVectorcall_Call, (PyObject *, PyObject *, PyObject *), 12) \
  X(PyObject *, PyObject_Str, (PyObject *), 2) \
  X(PyObject *, PyObject_RichCompare, (PyObject *, PyObject *, int), 2) \
  X(int, PyObject_CheckBuffer, (PyObject *), 11) \
  X(int, PyObject_GetBuffer, (PyObject *, Py_buffer *, int), 11) \
  X(void, PyBuffer_Release, (Py_buffer *), 11) \
  X(int, PyCallable_Check, (PyObject *), 2) \
  X(unsigned long, PyType_GetFlags, (PyObject *), 2) \
  X(int, PyType_IsSubtype, (PyObject *, PyObject *), 2) \
  X(void *, PyType_GetSlot, (PyObject *, int), 4) \
  X(PyObject *, PyType_GetName, (PyObject *), 11) \
  X(PyObject *, PyType_FromSpecWithBases, (PyType_Spec *, PyObject *), 3) \
  X(PyObject *, PyType_GenericAlloc, (PyObject *, Py_ssize_t), 2) \
  X(PyObject *, PyBool_FromLong, (long), 2) \
  X(PyObject *, PyLong_FromLongLong, (long long), 2) \
  X(PyObject *, PyLong_FromUnsignedLongLong, (unsigned long long), 2) \
  X(long long, PyLong_AsLongLongAndOverflow, (PyObject *, int *), 2) \
  X(unsigned long long, PyLong_AsUnsignedLongLong, (PyObject *), 2) \
  X(PyObject *, PyNumber_Index, (PyObject *), 2) \
  X(PyObject *, PyFloat_FromDouble, (double), 2) \
  X(double, PyFloat_AsDouble, (PyObject *), 2) \
  X(PyObject *, PyComplex_FromDoubles, (double, double), 2) \
  X(double, PyComplex_RealAsDouble, (PyObject *), 2) \
  X(double, PyComplex_ImagAsDouble, (PyObject *), 2) \
  X(PyObject *, PyUnicode_FromString, (const char *), 2) \
  X(PyObject *, PyUnicode_DecodeUTF8, (const char *, Py_ssize_t, const char *), 2) \
  X(const char *, PyUnicode_AsUTF8AndSize, (PyObject *, Py_ssize_t *), 10) \
  X(PyObject *, PyUnicode_AsEncodedString, (PyObject *, const char *, const char *), 2) \
  X(PyObject *, PyBytes_FromStringAndSize, (const char *, Py_ssize_t), 2) \
  X(int, PyBytes_AsStringAndSize, (PyObject *, char **, Py_ssize_t *), 2) \
  X(PyObject *, PyByteArray_FromStringAndSize, (const char *, Py_ssize_t), 2) \
  X(PyObject *, PyMemoryView_FromObject, (PyObject *), 2) \
  X(PyObject *, PyList_New, (Py_ssize_t), 2) \
  X(Py_ssize_t, PyList_Size, (PyObject *), 2) \
  X(PyObject *, PyList_GetItem, (PyObject *, Py_ssize_t), 2) \
  X(PyObject *, PyList_GetItemRef, (PyObject *, Py_ssize_t), 13) \
  X(int, PyList_SetItem, (PyObject *, Py_ssize_t, PyObject *), 2) \
  X(PyObject *, PySequence_List, (PyObject *), 2) \
  X(PyObject *, PyTuple_New, (Py_ssize_t), 2) \
  X(Py_ssize_t, PyTuple_Size, (PyObject *), 2) \
  X(PyObject *, PyTuple_GetItem, (PyObject *, Py_ssize_t), 2) \
  X(int, PyTuple_SetItem, (PyObject *, Py_ssize_t, PyObject *), 2) \
  X(PyObject *, PyDict_New, (void), 2) \
  X(int, PyDict_SetItem, (PyObject *, PyObject *, PyObject *), 2) \
  X(int, PyDict_SetItemString, (PyObject *, const char *, PyObject *), 2) \
  X(PyObject *, PyDict_GetItemWithError, (PyObject *, PyObject *), 2) \
  X(PyObject *, PyMapping_Items, (PyObject *), 2) \
  X(PyObject *, PyImport_ImportModule, (const char *), 2) \
  X(PyObject *, PyImport_GetModuleDict, (void), 2) \
  X(PyObject *, PyModule_New, (const char *), 2) \
  X(PyObject *, PyModule_GetNameObject, (PyObject *), 7) \
  X(int, PyModule_AddObjectRef, (PyObject *, const char *, PyObject *), 10) \
  X(int, PyModule_AddFunctions, (PyObject *, PyMethodDef *), 7) \
  X(PyObject *, PyModuleDef_Init, (void *), 5) \
  X(PyObject *, PyErr_NewExceptionWithDoc, (const char *, const char *, PyObject *, PyObject *), 2) \
  X(void, PyErr_SetString, (PyObject *, const char *), 2) \
  X(void, PyErr_SetObject, (PyObject *, PyObject *), 2) \
  X(PyObject *, PyErr_Occurred, (void), 2) \
  X(void, PyErr_Clear, (void), 2) \
  X(int, PyErr_ExceptionMatches, (PyObject *), 2) \
  X(int, PyErr_GivenExceptionMatches, (PyObject *, PyObject *), 2) \
  X(PyObject *, PyErr_GetRaisedException, (void), 12) \
  X(void, PyErr_SetRaisedException, (PyObject *), 12) \
  X(int, PyErr_CheckSignals, (void), 2) \
  X(PyObject *, PyErr_NoMemory, (void), 2) \
  X(int, PyGILState_Ensure, (void), 2) \
  X(void, PyGILState_Release, (int), 2) \
  X(Py_ssize_t, Py_REFCNT, (PyObject *), 14) \
  X(int, Py_AddPendingCall, (int (*)(void *), void *), 2) \
  X(PyObject *, PyModule_GetDict, (PyObject *), 2) \
  X(PyObject *, PyDict_GetItemString, (PyObject *, const char *), 2) \
  X(PyObject *, PyDict_Values, (PyObject *), 2) \
  X(int, PyList_Append, (PyObject *, PyObject *), 2) \
  X(void *, PyEval_SaveThread, (void), 2) \
  X(void, PyEval_RestoreThread, (void *), 2)

// Exported data: exception classes and None.
#define NGP_EXCS(X) \
  X(PyExc_TypeError) X(PyExc_ValueError) X(PyExc_OverflowError) \
  X(PyExc_RuntimeError) X(PyExc_AttributeError) X(PyExc_IndexError) \
  X(PyExc_RecursionError) X(PyExc_ImportError) X(PyExc_BufferError) X(PyExc_ReferenceError) X(PyExc_StopAsyncIteration) \
  X(PyExc_FileNotFoundError) X(PyExc_FileExistsError) X(PyExc_PermissionError) X(PyExc_TimeoutError)
