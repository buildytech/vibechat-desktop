package main

import (
	"testing"
	"time"
)

func TestConfirmWait(t *testing.T) {
	// A synchronous dialog (Windows): the answer is already in the channel when Show returns.
	for _, v := range []bool{true, false} {
		ch := make(chan bool, 1)
		ch <- v
		if got := confirmWait(ch, true, time.Minute); got != v {
			t.Errorf("sync %v: got %v", v, got)
		}
	}

	// Synchronous and no callback: the dialog closed without a mapped button (the Wails v3.1.0 Windows
	// Warning MessageBox bug). Must return false at once, not after the timeout.
	start := time.Now()
	if got := confirmWait(make(chan bool, 1), true, time.Minute); got {
		t.Fatal("sync with no answer: want false")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("sync with no answer waited %s, want return at once", d)
	}

	// Asynchronous (macOS, Linux): a later click is still accepted.
	ch := make(chan bool, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		ch <- true
	}()
	if got := confirmWait(ch, false, time.Second); !got {
		t.Fatal("async later click: want true")
	}

	// Asynchronous and no click: the timeout is Cancel, and it is not much longer than the timeout.
	start = time.Now()
	if got := confirmWait(make(chan bool, 1), false, 30*time.Millisecond); got {
		t.Fatal("async timeout: want false")
	}
	if d := time.Since(start); d < 20*time.Millisecond || d > 500*time.Millisecond {
		t.Fatalf("async timeout took %s, want about 30ms", d)
	}
}
