package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
)

// TestEachFunctionAtOnce checks that eachFunction runs every function's
// work at the same time, and reports every failure.
func TestEachFunctionAtOnce(t *testing.T) {
	fns := []*function.Function{{Name: "signer"}, {Name: "telemetry"}, {Name: "redeployer"}}
	var started sync.WaitGroup
	started.Add(len(fns))
	all := make(chan struct{})
	go func() { started.Wait(); close(all) }()

	err := eachFunction(fns, func(fn *function.Function) error {
		started.Done()
		select {
		case <-all:
		case <-time.After(2 * time.Second):
			return fmt.Errorf("%s waited for the others to start", fn.Name)
		}
		if fn.Name == "telemetry" {
			return nil
		}
		return fmt.Errorf("%s failed", fn.Name)
	})
	if want := "signer failed\nredeployer failed"; err == nil || err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
}
