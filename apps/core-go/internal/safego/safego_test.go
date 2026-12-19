package safego

import "testing"

func TestRecoverCatchesPanicAndRunsHook(t *testing.T) {
	var got any
	func() {
		defer Recover("test.worker", func(p any) { got = p })
		panic("boom")
	}()
	if got != "boom" {
		t.Fatalf("expected hook to receive panic value, got %v", got)
	}
}
