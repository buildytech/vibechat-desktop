package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	in := strings.Join([]string{
		"Authorization: Bearer abcdefghijklmnop123",
		"url /ws?ticket=tkt_0123456789abcdef&x=1",
		`{"apiKey":"crsr_ABCDEFGHIJKLMNOPQRSTUV"}`,
		"OPENAI sk-proj-AAAAAAAAAAAAAAAAAAAAAAAA",
		"password=hunter22hunter",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH PRIVATE KEY-----",
		"cursor key my-very-own-cursor-key-value",
		"AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ",
		"plain line stays",
	}, "\n")
	out := redact(in, []string{"my-very-own-cursor-key-value", "ab"})
	for _, leak := range []string{"abcdefghijklmnop123", "tkt_0123456789abcdef", "crsr_ABCD", "sk-proj-AAAA", "hunter22", "b3BlbnNzaC1rZXk", "my-very-own", "AGE-SECRET-KEY-1Q"} {
		if strings.Contains(out, leak) {
			t.Errorf("leaked %q in:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "plain line stays") || !strings.Contains(out, "Authorization: Bearer [redacted]") || !strings.Contains(out, "&x=1") {
		t.Fatalf("over-redacted:\n%s", out)
	}
}

func TestLogRing(t *testing.T) {
	r := newLogRing(3)
	fmt.Fprint(r, "a\nb\n")
	fmt.Fprint(r, "c\nd")
	fmt.Fprint(r, "\ne\n")
	if got := r.tail(10); got != "c\nd\ne" {
		t.Fatalf("tail %q", got)
	}
	if got := r.tail(1); got != "e" {
		t.Fatalf("tail 1 %q", got)
	}
}

func TestServerDiag(t *testing.T) {
	t.Setenv("ACME_API_KEY", "acme-secret-value-123")
	p := paths{data: t.TempDir()}
	ring := newLogRing(100)
	fmt.Fprintln(ring, "memory line acme-secret-value-123")
	journal := "2026-12-04T10:00:00+0300 host vibechat-server[1]: started\n"
	d := newServerDiag(p, "127.0.0.1:8787", ring)
	d.run = func(_ context.Context, name string, args ...string) ([]byte, int, error) {
		if name == "journalctl" {
			if journal == "" {
				return []byte("No journal files were opened due to insufficient permissions."), 1, nil
			}
			return []byte(journal), 0, nil
		}
		if name == "uname" {
			return nil, 0, errors.New("no uname")
		}
		return []byte(name + " out ACME acme-secret-value-123\n"), 0, nil
	}
	d.doctor = func(out io.Writer) int { fmt.Fprintln(out, "FAIL sandbox key=acme-secret-value-123"); return 1 }

	text, src, err := d.Logs(context.Background(), 50)
	if err != nil || src != "journal" || !strings.Contains(text, "started") {
		t.Fatalf("journal: %q %q %v", text, src, err)
	}
	journal = ""
	text, src, _ = d.Logs(context.Background(), 50)
	if src != "memory" || text != "memory line [redacted]" {
		t.Fatalf("memory: %q %q", text, src)
	}
	text, ok, err := d.Doctor(context.Background())
	if err != nil || ok || strings.Contains(text, "acme-secret") || !strings.Contains(text, "FAIL sandbox") {
		t.Fatalf("doctor: %q %v %v", text, ok, err)
	}
	z, name, err := d.Report(context.Background())
	if err != nil || !strings.HasPrefix(name, "vibechat-report-") || !strings.HasSuffix(name, ".zip") {
		t.Fatalf("report: %q %v", name, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		seen[f.Name] = true
		rc, _ := f.Open()
		body, _ := io.ReadAll(rc)
		rc.Close()
		if strings.Contains(string(body), "acme-secret") {
			t.Errorf("%s leaks the secret:\n%s", f.Name, body)
		}
	}
	for _, want := range []string{"system.txt", "doctor.txt", "log-memory.txt", "README.txt"} {
		if !seen[want] {
			t.Errorf("report misses %s: %v", want, seen)
		}
	}
}
