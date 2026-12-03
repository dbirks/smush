package snapshots

import (
	"github.com/dbirks/smush/internal/httpx"
)

// Problem constructors: everything that reaches a client is an *httpx.Problem.

func errInvalid(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeInvalidArgument, format, args...)
}

func errNotFound(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeNotFound, format, args...)
}

func errConflict(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeConflict, format, args...)
}

func errQuota(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeQuota, format, args...)
}

func errUnavailable(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeUnavailable, format, args...)
}

func errIncompatible(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeIncompatible, format, args...)
}

func errInternal(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeInternal, format, args...)
}

func errForbidden(format string, args ...any) error {
	return httpx.Errorf(httpx.CodeForbidden, format, args...)
}
