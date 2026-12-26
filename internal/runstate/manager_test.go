package runstate

import (
	"testing"
)

func TestManagerCancelAllAndShutdownFlag(t *testing.T) {
	manager := New()
	canceled := make(chan string, 2)
	manager.Register("run-1", func() { canceled <- "run-1" })
	manager.Register("run-2", func() { canceled <- "run-2" })

	if !manager.Cancel("run-1") {
		t.Fatal("Cancel(run-1) = false, want true")
	}
	if got := <-canceled; got != "run-1" {
		t.Fatalf("canceled run = %q, want run-1", got)
	}
	if manager.Cancel("missing") {
		t.Fatal("Cancel(missing) = true, want false")
	}
	if count := manager.CancelAll(); count != 2 {
		t.Fatalf("CancelAll() = %d, want 2 (registered entries, including already canceled)", count)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("CancelAll did not invoke remaining cancel function")
	}
	manager.Unregister("run-2")
	if manager.Cancel("run-2") {
		t.Fatal("unregistered run should not be cancellable")
	}

	if manager.ShuttingDown() {
		t.Fatal("ShuttingDown should default to false")
	}
	manager.SetShuttingDown(true)
	if !manager.ShuttingDown() {
		t.Fatal("ShuttingDown should be true after SetShuttingDown(true)")
	}
	manager.SetShuttingDown(false)
	if manager.ShuttingDown() {
		t.Fatal("ShuttingDown should be false after SetShuttingDown(false)")
	}
}
