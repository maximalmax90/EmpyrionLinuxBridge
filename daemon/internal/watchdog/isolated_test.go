package watchdog

import (
	"errors"
	"testing"
)

func TestShouldRestartIsolated(t *testing.T) {
	cases := []struct {
		online int
		err    error
		want   bool
	}{
		{0, nil, true},
		{1, nil, false},
		{0, errors.New("mod unreachable"), false},
	}
	for _, c := range cases {
		if got := shouldRestartIsolated(c.online, c.err); got != c.want {
			t.Errorf("shouldRestartIsolated(%d, %v) = %v, want %v", c.online, c.err, got, c.want)
		}
	}
}
