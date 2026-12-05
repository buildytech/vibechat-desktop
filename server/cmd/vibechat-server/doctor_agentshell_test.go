package main

import (
	"strings"
	"testing"
)

func TestAgentShellResult(t *testing.T) {
	c := agentShellResult("have make\nhave rg\nnone cargo\nnone tailwind\nhave headers\nnet closed\n")
	if c.level != "ok" || !strings.Contains(c.detail, "no network; make, rg, headers") {
		t.Fatalf("%+v", c)
	}
	if c := agentShellResult("miss make\nhave rg\nhave headers\nnet closed\n"); c.level != "warn" || !strings.Contains(c.detail, "missing make") {
		t.Fatalf("%+v", c)
	}
	if c := agentShellResult("have make\nhave rg\nhave headers\nnet open\n"); c.level != "FAIL" {
		t.Fatalf("an open network must fail: %+v", c)
	}
}
