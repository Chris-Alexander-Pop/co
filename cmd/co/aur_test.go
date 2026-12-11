package main

import (
	"reflect"
	"testing"

	"github.com/Chris-Alexander-Pop/co/internal/aur"
)

func TestFirstWaveSkipsDependents(t *testing.T) {
	order := []string{"libudev0-shim", "openlinkhub"}
	deps := map[string][]string{"openlinkhub": {"libudev0-shim"}}
	got := aur.Ready(order, deps, nil)
	want := []string{"libudev0-shim"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("first wave %v", got)
	}
}

func TestSkipAndContinue(t *testing.T) {
	stop := []string{"", "n", "N", "no", "No", "NO", "yeah", "yep", " "}
	for _, answer := range stop {
		if skipAndContinue(answer) {
			t.Fatalf("answer %q should stop", answer)
		}
	}
	for _, answer := range []string{"y", "Y", "yes", "YES", " Yes "} {
		if !skipAndContinue(answer) {
			t.Fatalf("answer %q should skip", answer)
		}
	}
}
