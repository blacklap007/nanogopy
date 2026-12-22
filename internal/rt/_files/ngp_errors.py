import functools
from types import CoroutineType


def go_errors(mapping, /):
    """Decorator that translates exceptions for Go.

    The keys of mapping are exception classes or tuples of them. The values are
    the classes to raise instead: exceptions of this module, which Go recognizes
    with errors.Is, or FileNotFoundError, FileExistsError, PermissionError or
    TimeoutError. The first matching key wins. Exceptions of this module that
    the function raises itself are not translated.

    Also works for async functions. There, only subclasses of Exception are
    translated, because the others include cancellation.
    """
    pairs = [(k if isinstance(k, tuple) else (k,), v) for k, v in mapping.items()]
    for keys, new in pairs:
        for k in keys:
            if not (isinstance(k, type) and issubclass(k, BaseException)):
                raise TypeError(f"go_errors: {k!r} is not an exception class")
        if not (isinstance(new, type) and issubclass(new, KNOWN)):
            raise TypeError(f"go_errors: Go does not recognize {new!r}")

    def translate(e):
        """Returns the exception to raise instead of e, or None."""
        if not isinstance(e, GoError):
            for keys, new in pairs:
                if isinstance(e, keys):
                    if isinstance(e, new):
                        break
                    text = str(e)
                    return new(type(e).__name__ + (": " + text if text else ""))
        return None

    async def wait(coro):
        try:
            return await coro
        except Exception as e:
            if (new := translate(e)) is None:
                raise
            raise new from e

    def decorate(fn):
        flags = getattr(getattr(fn, "__code__", None), "co_flags", 0)
        if flags & 0x220:  # the body of a generator does not run during the call
            raise TypeError("go_errors: generator functions are not supported")
        if flags & 0x80:

            @functools.wraps(fn)
            async def wrapper(*args, **kwargs):
                return await wait(fn(*args, **kwargs))

            return wrapper

        @functools.wraps(fn)
        def wrapper(*args, **kwargs):
            try:
                r = fn(*args, **kwargs)
            except BaseException as e:
                if (new := translate(e)) is None:
                    raise
                raise new from e
            # From functools.partial and the like.
            return wait(r) if type(r) is CoroutineType else r

        return wrapper

    return decorate
