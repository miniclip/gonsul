package util

import (
	"errors"
	"fmt"
	"strings"
)

// Exit codes, documented in the README.
const (
	ErrorDeleteNotAllowed       = 10
	ErrorBadParams              = 20
	ErrorFailedConsulConnection = 30
	ErrorFailedConsulTxn        = 31
	ErrorFailedReadingResponse  = 40
	ErrorFailedJsonDecode       = 51
	ErrorFailedCloning          = 60
	ErrorFailedMustache         = 70
	ErrorFailedHTTPServer       = 80
)

// Error ends gonsul with Code as its exit code.
type Error struct {
	Code int
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func Errorf(code int, format string, args ...any) error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

func ExitCode(err error) int {
	var e *Error
	switch {
	case err == nil:
		return 0
	case errors.As(err, &e):
		return e.Code
	default:
		return 1
	}
}

// DeletesRefused comes wrapped in ErrorDeleteNotAllowed: the sync would delete Paths
// but --allow-deletes=false.
type DeletesRefused struct {
	Paths []string
}

func (e *DeletesRefused) Error() string {
	return "stopping as there are deletes and Gonsul is running without delete permission (--allow-deletes=false). Would delete: " + strings.Join(e.Paths, ", ")
}
