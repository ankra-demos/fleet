package main

import "testing"

func TestInvalidFlags(t *testing.T) {
	for _, args := range [][]string{nil, {"--unknown"}, {"--config", "missing", "--listen-address", "invalid"}, {"--config", "missing", "extra"}} {
		if run(args) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
