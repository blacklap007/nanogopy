# nanogopy: design

Status: **implemented**, with the limits listed in [section 12](#12-evidence-risks-and-test-plan).

## 1. Summary

`nanogopy` turns an ordinary Go package into a Python extension module. It is an alternative to
[gopy](https://github.com/go-python/gopy) and follows the architecture of
[nanobind](https://github.com/wjakob/nanobind): a small shared runtime driven by compact data
descriptors, instead of large amounts of generated glue.

```console
$ nanogopy build ./counter                       # counter.abi3.so + counter.pyi, for this machine
$ nanogopy wheel -target all -version 1.0 ./counter  # wheels for Linux, macOS and Windows, from one host
```

| Goal | How it is met |
|---|---|
| Stable ABI | One `cp312-abi3` binary per platform works on CPython 3.12 and later |
| Cross-compilation first | No target Python, headers, import library or SDK is needed; `zig cc` is the only extra tool |
| Free-threading (optional) | The same machine code also exposes the 3.15 `abi3t` entry point |
| Low call overhead | Exactly one C→Go transition for an ordinary call |
| Plain Go source | Bound packages import nothing from nanogopy, unless they want to hold arbitrary Python objects |

**Non-goals for v1:** PyPy/GraalPy, subinterpreters, CPython older than 3.12, free-threaded 3.13/3.14,
running Python from a Go program, generic Go functions, and live access to package variables.

## 2. What changes compared with gopy

| | gopy | nanogopy |
|---|---|---|
| ABI | One build per Python minor version | One stable-ABI build per platform |
| Build needs | Target Python + headers, pybindgen, C compiler | Go + a C compiler |
| Cross-compile | Effectively unsupported | Same command, `-target os/arch` |
| Glue | Generated C and Python wrappers | Fixed C runtime + descriptor tables + typed Go thunks |
| Slices and maps | Proxy objects, one crossing per element | Converted in bulk; buffers can be borrowed without a copy |
| Python callbacks | Valid only until the bound function returns | Can be stored and called later from any goroutine |
| Typing | None | `.pyi` and `py.typed` always generated |

Ideas taken from nanobind: the 3.12 stable-ABI floor, a vectorcall function type, descriptor-driven dispatch,
instance data stored inside the Python object, opt-in zero-copy arrays, stub generation, and "convert by copy unless told otherwise".

The main difference: nanobind bindings are declared by hand in C++. nanogopy keeps gopy's behaviour of
**binding exported identifiers automatically**, with optional comment directives for tuning.

## 3. Architecture

```
          build time                                        run time
┌───────────────────────────┐            Python call  obj.add(1, [2.0, 3.0])
│ go/packages: load package │                 │
│   (with target GOOS/ARCH) │                 ▼
│            │              │     ┌─ C runtime (fixed code) ────────────────┐
│            ▼              │     │ vectorcall → match args to descriptor   │
│ model: types, funcs, docs │     │ encode args into one flat buffer        │
│            │              │     │ release GIL                             │
│   ┌────────┼────────┐     │     └──────────────┬──────────────────────────┘
│   ▼        ▼        ▼     │                    │  the only crossing
│ thunks  descriptors .pyi  │     ┌──────────────▼──────────────────────────┐
│  (Go)      (C)            │     │ Go: thunk[id] decodes, calls, encodes   │
│            │              │     └──────────────┬──────────────────────────┘
│   go build + zig cc       │                    ▼
└───────────────────────────┘     C: take GIL, decode result → Python object
```

Three parts:

1. **Generator** (`nanogopy` command, Go). Loads the package with `go/packages` *for the target platform*, so build tags resolve correctly. Emits Go thunks, C descriptor tables and stubs.
2. **C runtime** (~fixed size, embedded in the command). Owns everything that touches Python: argument parsing, conversion, types, errors.
3. **Go runtime** (embedded). Handle table, buffer encoder/decoder, panic recovery.

Generated Go code is statically typed; reflection is used only to convert the contents of `any` values.

### Where generated code lives

The files go in a temporary `.nanogopy-*/` directory at the user's module root, removed after the build.
Being inside the module means `go.mod`, vendoring, workspaces and `internal/` packages all work unchanged.
Go ignores dot-directories in `./...`. A `-keep` flag retains it for debugging.

`go build -overlay`, which would avoid touching the tree at all, was tried and fails: cgo needs the directory to exist.

## 4. Stable ABI strategy

### 4.1 Resolve the C API at load time

The extension does not link against Python. At import, the runtime fills a table of function pointers:

- Linux and macOS: `dlsym(RTLD_DEFAULT, name)`
- Windows: `GetProcAddress` on the already loaded `python3XY[t].dll`

This works because every stable-ABI function is guaranteed to be a real exported symbol. Benefits:

- **No Python files are needed for the target**, not even an import library on Windows. This is what makes cross-compilation simple.
- Newer functions can be used when present (`PyList_GetItemRef` from 3.13) while still loading on 3.12.
- A missing function becomes a clear `ImportError`, not a linker message.

Costs: an indirect call, comparable to a normal PLT call; and `abi3audit` cannot see the imports.
To compensate, the table is a single file listing each function and the version that added it, and a test
checks every entry against CPython's own `Misc/stable_abi.toml`.

### 4.2 No knowledge of object layout

`PyObject` is treated as opaque. Per-object data is reached with `PyObject_GetTypeData` (3.12), and refcounts
change only through functions. The one exception is the `PyModuleDef` header used by the abi3 entry point.

Python 3.12 and 3.13 ignore `Py_RELATIVE_OFFSET` on `__vectorcalloffset__`, so that offset is measured at import and given as an absolute value.

### 4.3 Two entry points, one binary

| Entry point | Used by | ABI |
|---|---|---|
| `PyInit_<name>` (multi-phase init) | 3.12 – 3.14 | `abi3` |
| `PyModExport_<name>` (PEP 793) | 3.15+, with and without GIL | `abi3`, `abi3t` |

Free-threaded 3.13/3.14 have no stable ABI; if loaded there by accident the module raises `ImportError`.

The compiled code is identical, but the file suffix differs, so two wheels can be made from one compile:

| Wheel tag | File | Runs on |
|---|---|---|
| `cp312-abi3-<platform>` (default) | `.abi3.so` / `.pyd` | 3.12+ with GIL |
| `cp315-abi3.abi3t-<platform>` (`-freethreaded`) | `.abi3t.so` / `.pyd` | 3.15+, both builds |

## 5. Cross-compilation

A target is `os/arch`, with an optional libc. Each one maps to a zig triple and wheel tag:

| Target | zig triple | Wheel platform |
|---|---|---|
| `linux/amd64`, `linux/arm64` | `*-linux-gnu.2.17` | `manylinux_2_17_*` |
| `linux/amd64/musl`, `linux/arm64/musl` | `*-linux-musl` | `musllinux_1_2_*` |
| `darwin/amd64`, `darwin/arm64` | `*-macos.12.0` | `macosx_12_0_*` |
| `windows/amd64`, `windows/arm64` | `*-windows-gnu` | `win_amd64`, `win_arm64` |

**Compiler choice**, first match wins: `NANOGOPY_CC_<os>_<arch>`; the system compiler for a local `build`;
zig from `$PATH`; `python -m ziglang` (`pip install ziglang`). `wheel` always prefers zig, because the
system compiler would tie the wheel to the host's glibc.

**macOS without an SDK.** Go needs link stubs for `libresolv`, `CoreFoundation` and `Security`, which zig does not include.
nanogopy generates small text `.tbd` files listing only the symbols the installed Go toolchain imports.
Packages whose own cgo code uses other Apple frameworks still need a real SDK (`-sdk PATH`).

**Packages that use cgo themselves** work if their C code compiles under zig; third-party C libraries must be supplied for the target.

Targets build in parallel, with shared Go and zig caches.

**musl does not work.** It is not part of `-target all`, and building for it is an error without `-experimental`, so that
nobody publishes a wheel that installs but cannot be imported. Go accesses thread-local storage in a way (`TPOFF64`/`TPREL64`
relocations) that glibc tolerates in libraries loaded at run time but musl rejects. Tested on Alpine 3.25 with
Python 3.14 and Go 1.27.1, on amd64 (musl 1.2.6) and arm64 (under QEMU): the import fails with
`initial-exec TLS resolves to dynamic definition`. Loading the module with `LD_PRELOAD` instead crashes Python at startup; the cause was not investigated.

## 6. Call path

**One crossing.** The C side converts all arguments into one flat buffer of 8-byte slots, calls
`nanogopy_dispatch(function_id, frame)`, and converts the reply. Small frames live on the C stack, so an
ordinary call allocates nothing in C.

- Short strings are copied into the buffer; long strings pass a pointer, with a reference held for the call.
- Large results are pinned with `runtime.Pinner` and copied once, directly into the Python object.
- Nested containers use the same encoding recursively. Objects found inside containers are kept referenced until the call ends, so another thread cannot free them.

**GIL.** Released around every Go call by default, so blocking Go code never stalls Python or deadlocks with callbacks.
`//py:hold-gil` skips this for very short functions. Field access keeps the GIL.

## 7. Type mapping

| Go | Python | Notes |
|---|---|---|
| `bool`, integers, floats, `complex` | `bool`, `int`, `float`, `complex` | Out-of-range integers raise `OverflowError` |
| `string` | `str` | Invalid UTF-8 from Go uses `surrogateescape` |
| `[]byte` | `bytes` | Accepts any bytes-like object |
| `[]T`, `[N]T` | `list` | Numeric slices also accept buffers (NumPy, `array`) |
| `map[K]V` | `dict` | |
| struct `T`, `*T` | class `T` | Wraps a Go pointer; `nil` ↔ `None` |
| Named ints/strings with constants | `IntEnum` / `StrEnum` | |
| Interface in a bound package | class | Accepts Go objects, or Python objects with matching methods |
| `func(...)` | callable, also `async def` | Both directions; may be stored and called later |
| `*py.Object` | any object | A reference Go owns; see [gc.md](gc.md) |
| `*py.Subscription` | `GoSubscription` | A callback with a bounded queue; see [queue.md](queue.md) |
| `iter.Seq`, `iter.Seq2`, `<-chan T` | iterator | Results only |
| `time.Time`, `time.Duration` | `datetime`, `timedelta` | Truncated to microseconds |
| `any` | dynamic | Basic types, lists, dicts and bound classes |
| trailing `error` | exception | See section 9 |
| leading `context.Context` | hidden | Cancelled by Ctrl-C |

Anything unsupported is **skipped with a printed reason**. `-strict` makes that an error.

### API shape

- Names become `snake_case`; types keep their Go names. `-names go` keeps the original names.
- `NewT(...)` becomes the constructor `T(...)`. Without one, `T(field=value, ...)` is available.
- Parameter names work as keywords, variadics become `*args`, and Go doc comments become docstrings.
- `String()` becomes `__str__`.
- Several packages can be bound together, sharing one Go runtime. The package marked `//py:root`, or else the one with the module's name, is the top-level module; the others are submodules. `//py:no-root` excludes a package from this. A package has only one place, so that `__module__`, pickling and type checkers agree on it.

### Directives

```go
//py:name __getitem__       // rename; also how to define any special method
//py:default step=1         // default argument values
//py:borrow data            // slice aliases Python's buffer for this call, read-only
//py:inout data             // same, writable
//py:return memoryview      // numeric slice as a buffer instead of a list
//py:async                  // awaited by Python; see async.md
//py:hold-gil
//py:skip
//py:root                   // above the package clause: this package is the top-level module
//py:no-root                // above the package clause: always a submodule, if there are several packages
```

### Example

```go
// Counter counts things.
type Counter struct{ Step int }

//py:default step=1
func NewCounter(step int) (*Counter, error) { ... }

// Sum adds all values.
func Sum(xs []float64) float64 { ... }
```

```python
class Counter:
    """Counter counts things."""
    step: int
    def __init__(self, step: int = 1) -> None: ...

def sum(xs: Sequence[float] | Buffer) -> float: ...
```

## 8. Object lifetime

A Python object holds a **handle** (index into a Go-side table), never a Go pointer that C would dereference.
The table entry keeps the Go value alive; deallocating the Python object releases it.

- C checks the Python type before each call, so a handle always refers to the expected Go type.
- Struct-valued fields return a pointer *into* the parent, so `obj.inner.x = 1` works. Go's garbage collector keeps the parent alive, which removes the need for nanobind's `keep_alive`.
- Slice and map fields return **copies**: `obj.items.append(x)` does not change the Go value. This matches nanobind's converters and will be documented prominently.
- Two wrappers of the same pointer compare equal and hash equal, but may not be the same object under `is`.
- A class that binds `__eq__` becomes unhashable unless it also binds `__hash__`, as in Python. Special binary methods return `NotImplemented` for foreign operand types.
- Go can hold Python objects for as long as it likes. References are given back soon after Go's garbage collector finds them unused, or at once with `Release`.
- A module name from Python's standard library is an error. Python would import its own module instead of an installed one, and a module built in place would hide Python's.
- If a name in a module equals a Python builtin, the module gets an `__all__` without it. The name itself stays available.
- Builds are reproducible. The generated package always has the path `.nanogopy`, which exists only as an overlay, so that builds can run at the same time. Go's build ID and Git stamp are left out, and in DLLs a hash replaces the linker's time stamp and build ID, which vary with zig.
- Reference cycles running through both Go and Python are collected, except on free-threaded Python. [gc.md](gc.md) describes how.

## 9. Errors

- A returned `error` raises `GoError`, a `RuntimeError` subclass defined per module.
- Exported `var ErrX = errors.New(...)` values become subclasses `ErrX`, matched with `errors.Is`.
- A panic raises `GoPanic` with the Go stack attached. A panic in a goroutine the package starts still ends the process, as it does in any Go program.
- An exception in a Python callback becomes a Go `error` when the callback's signature has one, otherwise a panic. If it travels back to Python, the **original exception** is raised again.
- In Go, `errors.Is(err, ErrX)` recognizes a Python exception of class `ErrX`, and the standard Go errors that correspond to `FileNotFoundError`, `FileExistsError`, `PermissionError` and `TimeoutError`. `errors.As` with a `*py.Error` gives the class name, message, traceback and exception object.
- `go_errors`, in the top-level module, is a decorator that replaces other exceptions by ones Go recognizes: `@go_errors({KeyError: ErrNotFound})`. The original stays available as `__cause__`.

## 10. Go runtime limits

| Issue | Handling |
|---|---|
| `fork()` breaks the Go runtime | Detected; later calls raise `RuntimeError` instead of hanging. Use `spawn` or `forkserver` |
| Module cannot be unloaded | Go shared libraries stay loaded |
| Several nanogopy modules in one process | Each has its own Go runtime and types are not shared; bind packages together instead |
| Interpreter shutdown | Callbacks are refused once shutdown begins; exit waits up to 2 s for those already running |
| Go 1.26 and 1.27 can freeze for up to 60 s when many threads enter C during a collection | A timer limits this; see [gc.md](gc.md) |

## 11. Free-threading

Low cost because the design already avoids what breaks: no object layout, no borrowed list references where
an owned alternative exists, and shared runtime state behind locks or atomics. The module declares
`Py_MOD_GIL_NOT_USED`. As in Go, protecting a bound object's own data from races is the package author's job;
without the GIL those races become easier to trigger.

**Limitation:** reference cycles that run through both Go and Python are never freed on free-threaded Python. Finding them
needs a moment in which no Python thread changes references. Holding the GIL provides that; the stable ABI has no
replacement for it, also not in 3.15. This is why the GIL build is the default. See [gc.md](gc.md#6-limits).

## 12. Evidence, risks and test plan

### Verified (Go 1.27.1, on GitHub Actions 1.27.5; zig 0.17.1)

| Claim | Result |
|---|---|
| One binary runs on every Python version | Same test suite passes on 3.12, 3.13, 3.14, 3.15 and free-threaded 3.15, `linux/amd64` |
| Windows works | Same suite and the stress tests pass on `windows/amd64` (Windows Server 2025) and `windows/arm64` (Windows 11), Python 3.12, 3.14 and free-threaded 3.15, for wheels built with zig there; also on `windows/amd64` with Python 3.13 under Wine, cross-compiled on Linux. The fork and signal tests do not apply there |
| Linux on ARM64 works | Same suite and the stress tests pass on `linux/arm64`, Python 3.12, 3.14 and free-threaded 3.15, on Ubuntu 24.04 on real hardware; on 3.15 the suite passes in a QEMU virtual machine |
| macOS on ARM64 works | Same suite and the stress tests pass on `darwin/arm64`, Python 3.12, 3.14 and free-threaded 3.15 on macOS 26, and 3.14 on macOS 27, for wheels built with zig on the Mac; except on free-threaded 3.15, the suite also passes for modules built with the local C compiler |
| macOS on Intel works | The same as on ARM64 passes on `darwin/amd64` on an Intel Mac with macOS 26; wheels cross-compiled on an ARM64 Mac pass on Python 3.14 on macOS 27 under Rosetta |
| Free-threaded 3.14 is refused cleanly | `ImportError` with an explanation |
| No leaks | Live Go objects return to the starting count after 200 rounds of mixed use |
| Cross-compilation from one host | All 8 targets build without target Python, headers or SDK, including `net/http` on macOS |
| Builds do not depend on the host | Linux on x86-64 and macOS on ARM64 gave identical `darwin/arm64` and `darwin/amd64` wheels of `examples/counter`, with Go 1.27.1 and zig 0.17.1 |
| glibc 2.17 floor | Highest symbol version used is 2.17 |
| Only stable-ABI functions are used | Unit test against CPython's list |
| Wheels and stubs | Install with a standard installer; stubs pass `mypy --strict` |

### Not verified

| Gap | Consequence |
|---|---|
| Python 3.13 and 3.15 with the GIL were tested only on `linux/amd64`, except 3.13 under Wine and 3.15 on emulated `linux/arm64` | None expected, since all versions use the same binary |
| No comparison with gopy | The README gives absolute numbers only |

### Tests

1. Unit tests for the generator, and the ABI table check from section 4.1.
2. One Python test suite over a feature-complete example package, on 3.12, 3.13, 3.14, 3.15 and 3.15 free-threaded.
3. Leak, multi-thread, fork and Ctrl-C tests.
4. A torture suite for references between the two heaps; see [gc.md](gc.md).
5. A suite for awaiting in both directions, with asyncio, uvloop and trio; see [async.md](async.md). Set `NANOGOPY_SLOW=10` to relax its time limits on emulators.
6. Suites 2 to 5 on GitHub Actions, on the six platforms that work; see `.github/workflows/test.yml`. Each builds its own wheels with zig.
7. Cross-built wheels under emulation, through `NANOGOPY_PYTHONS`. Done for Windows. `linux/arm64` was tested by copying the wheels into an ARM64 virtual machine. Both musl targets fail to load.

## 13. Decisions

| # | Decision | Chosen | Alternative considered |
|---|---|---|---|
| 1 | Binding style | Automatic, tuned by comments | Explicit registration in Go code |
| 2 | Oldest Python | 3.12 | 3.11 or older, losing stable-ABI vectorcall and `PyObject_GetTypeData` |
| 3 | Python names | `snake_case`; `-names go` keeps Go names | Go names by default |
| 4 | C API access | Looked up at load time | Normal linking: visible to `abi3audit`, needs an import library on Windows |
| 5 | Project name | `nanogopy` | The Go module path is `github.com/blacklap007/nanogopy` |
