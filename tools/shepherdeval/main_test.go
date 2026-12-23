package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jhjaggars/comebye/internal/shepherdeval"
)

// A loop over runs goes on past a failed run, and stops at the first sign-in failure.
func TestRunsStopAtTheFirstSignInFailure(t *testing.T) {
	for name, c := range map[string]struct {
		second     error
		made, exit int
	}{
		"all good":   {nil, 4, 0},
		"one failed": {errors.New("herdr"), 4, 1},
		"sign-in":    {fmt.Errorf("refusing to start: %w: ended", shepherdeval.ErrSignIn), 2, signInExit},
	} {
		made := 0
		exit := runAll(context.Background(), 4, func(i int) error {
			made++
			if i == 2 {
				return c.second
			}
			return nil
		}, io.Discard)
		if made != c.made || exit != c.exit {
			t.Errorf("%s: %d runs made, exit %d; want %d and %d", name, made, exit, c.made, c.exit)
		}
	}
}
