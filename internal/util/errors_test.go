package util

import (
	"errors"
	"fmt"
	"testing"
)

func TestExitCode(t *testing.T) {
	refused := &Error{Code: ErrorDeleteNotAllowed, Err: &DeletesRefused{Paths: []string{"a"}}}
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"nil":           {nil, 0},
		"coded":         {Errorf(ErrorFailedConsulTxn, "x"), ErrorFailedConsulTxn},
		"wrapped coded": {fmt.Errorf("in Batch 2: %w", Errorf(ErrorFailedConsulTxn, "x")), ErrorFailedConsulTxn},
		"refused":       {fmt.Errorf("ctx: %w", refused), ErrorDeleteNotAllowed},
		"uncoded":       {errors.New("x"), 1},
	} {
		if got := ExitCode(tc.err); got != tc.want {
			t.Errorf("%s: ExitCode = %d, want %d", name, got, tc.want)
		}
	}

	var paths *DeletesRefused
	if !errors.As(fmt.Errorf("ctx: %w", refused), &paths) || paths.Paths[0] != "a" {
		t.Error("DeletesRefused must stay reachable through wrapping")
	}
}
