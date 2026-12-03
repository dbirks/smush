package cli

import (
	"errors"
	"strings"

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

// cobraUsageMarkers are the messages Cobra and pflag produce for command-line mistakes that never
// reach a command body: unknown/invalid flags, missing required flags and argument-count errors.
var cobraUsageMarkers = []string{
	"unknown command",
	"unknown flag",
	"unknown shorthand flag",
	"flag needs an argument",
	"invalid argument",
	"required flag(s)",
	"accepts ",
	"requires at least",
	"requires exactly",
	"subcommand is required",
	"unknown subcommand",
}

// usageError reports whether err is a usage error, which CLI-01 maps to exit code 2 (M1-R-012).
// Already-classified errors win: an ExitError keeps its Usage flag and a command that reported a
// Problem is a command failure. Anything else that was rejected before a command body ran, or that
// carries one of Cobra's own usage messages, is a usage error.
func usageError(err error, ran bool) bool {
	if err == nil {
		return false
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Usage
	}
	if problemFrom(err) != nil {
		return false
	}
	msg := err.Error()
	for _, m := range cobraUsageMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return !ran
}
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
