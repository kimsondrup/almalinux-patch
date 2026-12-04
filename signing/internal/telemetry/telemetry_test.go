package telemetry

import (
	"context"
	"runtime"
	"testing"
)

func TestResource(t *testing.T) {
	res, err := newResource(context.Background(), "kmod-cachefiles-signer", "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range res.Attributes() {
		got[string(kv.Key)] = kv.Value.Emit()
	}
	for k, want := range map[string]string{
		"service.name":            "kmod-cachefiles-signer",
		"service.version":         "1.2.3",
		"process.runtime.name":    "go",
		"process.runtime.version": runtime.Version(),
		"telemetry.sdk.language":  "go",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}
