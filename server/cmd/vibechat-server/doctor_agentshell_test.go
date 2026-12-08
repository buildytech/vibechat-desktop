package main

import (
	"strings"
	"testing"
)

func TestAgentShellResult(t *testing.T) {
	c := agentShellResult("have make\nhave rg\nnone cargo\nnone tailwind\nhave headers\nnet closed\n")
	if c.level != "ok" || !strings.Contains(c.detail, "no network, own PID namespace; make, rg, headers") {
		t.Fatalf("%+v", c)
	}
	if c := agentShellResult("miss make\nhave rg\nhave headers\nnet closed\n"); c.level != "warn" || !strings.Contains(c.detail, "missing make") {
		t.Fatalf("%+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nhave ui8px\nhave headers\nnet closed\n"); c.level != "ok" || !strings.Contains(c.detail, "ui8px") {
		t.Fatalf("%+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nmiss ui8px(node)\nhave headers\nnet closed\n"); c.level != "warn" || !strings.Contains(c.detail, "ui8px(node)") {
		t.Fatalf("a ui8px that cannot run is a warning: %+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nhave headers\nnet open\n"); c.level != "FAIL" {
		t.Fatalf("an open network must fail: %+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nhave headers\nnet closed\npidns shared\nkeyenv absent\n"); c.level != "FAIL" {
		t.Fatalf("a shared PID namespace must fail: %+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nhave headers\nnet closed\npidns own\nkeyenv present\n"); c.level != "FAIL" {
		t.Fatalf("a Cursor key in the shell environment must fail: %+v", c)
	}
}
