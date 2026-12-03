package cli

import (
	"errors"
	"github.com/dbirks/smush/internal/httpx"
)

type ExitError struct {
	Problem *httpx.Problem
	Usage   bool
}

func (e *ExitError) Error() string {
	if e.Problem == nil {
		return "error"
	}
	return e.Problem.Error()
}
func (e *ExitError) Unwrap() error              { return e.Problem }
func asExit(err error, target **ExitError) bool { return errors.As(err, target) }
func problemFrom(err error) *httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	return nil
}
func internalProblem(err error) *httpx.Problem { return httpx.Errorf(httpx.CodeInternal, "%s", err) }
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var e *ExitError
	if errors.As(err, &e) && e.Usage {
		return 2
	}
	p := problemFrom(err)
	if p == nil {
		return 1
	}
	switch p.Code {
	case httpx.CodeInvalidArgument:
		return 2
	case httpx.CodeUnauthenticated:
		return 3
	case httpx.CodeForbidden, httpx.CodeDenied:
		return 4
	case httpx.CodeNotFound:
		return 5
	case httpx.CodeConflict, httpx.CodeStaleRevision:
		return 6
	case httpx.CodeUnavailable, httpx.CodeOffline:
		return 7
	case httpx.CodeTimeout:
		return 8
	}
	return 1
}
