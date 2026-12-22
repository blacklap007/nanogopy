import functools


def go_errors(mapping, /):
    """Decorator that translates exceptions for Go.

    The keys of mapping are exception classes or tuples of them. The values are
    the classes to raise instead: exceptions of this module, which Go recognizes
    with errors.Is, or FileNotFoundError, FileExistsError, PermissionError or
    TimeoutError. The first matching key wins. Exceptions of this module that
    the function raises itself are not translated.
    """
    pairs = [(k if isinstance(k, tuple) else (k,), v) for k, v in mapping.items()]
    for keys, new in pairs:
        for k in keys:
            if not (isinstance(k, type) and issubclass(k, BaseException)):
                raise TypeError(f"go_errors: {k!r} is not an exception class")
        if not (isinstance(new, type) and issubclass(new, KNOWN)):
            raise TypeError(f"go_errors: Go does not recognize {new!r}")

    def decorate(fn):
        # The body of these does not run during the call.
        if getattr(getattr(fn, "__code__", None), "co_flags", 0) & 0x2A0:
            raise TypeError("go_errors: async and generator functions are not supported")

        @functools.wraps(fn)
        def wrapper(*args, **kwargs):
            try:
                return fn(*args, **kwargs)
            except GoError:
                raise
            except BaseException as e:
                for keys, new in pairs:
                    if isinstance(e, keys):
                        if isinstance(e, new):
                            raise
                        text = str(e)
                        raise new(type(e).__name__ + (": " + text if text else "")) from e
                raise

        return wrapper

    return decorate
