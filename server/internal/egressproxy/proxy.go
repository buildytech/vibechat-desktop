// Package egressproxy is a small HTTP(S) CONNECT proxy the host runs for an allowlist-mode agent (ADR 0015): Pi's
// shell has no route of its own (a network namespace with only loopback) and talks to this proxy through a Unix
// socket; the proxy, on the host, allows only the project's hosts.
package egressproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

// Server is one proxy: a Unix or TCP listener that forwards only to Policy.AllowsHost names.
type Server struct {
	ln       net.Listener
	p        netpolicy.Policy
	s        *http.Server
	dialHTTP func(*http.Request) (*http.Response, error) // tests
}

// ListenUnix starts a proxy on a Unix socket (0600). The caller removes the file after Close.
func ListenUnix(path string, p netpolicy.Policy) (*Server, error) {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return serve(ln, p), nil
}

// ListenTCP starts a proxy on a TCP address (use "127.0.0.1:0" for a free loopback port).
func ListenTCP(addr string, p netpolicy.Policy) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return serve(ln, p), nil
}

func serve(ln net.Listener, p netpolicy.Policy) *Server {
	sv := &Server{ln: ln, p: p}
	sv.s = &http.Server{Handler: sv, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	go func() { _ = sv.s.Serve(ln) }()
	return sv
}

// Addr is the listener address (a host:port or a Unix path).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the proxy.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.s.Shutdown(ctx)
	return s.ln.Close()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if r.Method != http.MethodConnect && r.URL != nil && r.URL.Host != "" {
		host = r.URL.Host
	}
	if !s.p.AllowsHost(host) {
		http.Error(w, "proxy: host not on this project's allowlist", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		s.connect(w, r, host)
		return
	}
	s.forward(w, r)
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request, host string) {
	addr, err := connectAddr(host)
	if err != nil {
		http.Error(w, "proxy: bad host", http.StatusBadRequest)
		return
	}
	up, err := net.DialTimeout("tcp", addr, 20*time.Second)
	if err != nil {
		http.Error(w, "proxy: could not reach host", http.StatusBadGateway)
		return
	}
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "proxy: hijack not supported", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	client, bufrw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if bufrw.Reader.Buffered() > 0 {
		if _, err := io.CopyN(up, bufrw.Reader, int64(bufrw.Reader.Buffered())); err != nil {
			return
		}
	}
	_ = bufrw.Flush()
	splice(client, up)
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request) {
	if r.URL == nil || !r.URL.IsAbs() {
		http.Error(w, "proxy: absolute URL required", http.StatusBadRequest)
		return
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), r.Body)
	if err != nil {
		http.Error(w, "proxy: bad request", http.StatusBadRequest)
		return
	}
	out.Header = r.Header.Clone()
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authenticate")
	out.Header.Del("Proxy-Authorization")
	var res *http.Response
	if s.dialHTTP != nil {
		res, err = s.dialHTTP(out)
	} else {
		res, err = http.DefaultTransport.RoundTrip(out)
	}
	if err != nil {
		http.Error(w, "proxy: could not reach host", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for k, vs := range res.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func connectAddr(host string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", errors.New("empty host")
	}
	if !strings.Contains(host, ":") || strings.HasPrefix(host, "[") && !strings.Contains(host, "]:") {
		host += ":443"
	}
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return "", err
	}
	if net.ParseIP(h) != nil {
		return "", errors.New("raw IP")
	}
	return net.JoinHostPort(h, port), nil
}

func splice(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	copy := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if c, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
	}
	go copy(a, b)
	go copy(b, a)
	wg.Wait()
}

// RelayMain is `vibechat-server --proxy-relay <unix> <listen>`: accept TCP on listen (loopback) and splice each
// connection to the host's Unix proxy, then stay until stdin/the parent dies. Used inside Pi's tool-shell netns.
func RelayMain(sock, listen string) int {
	if err := Relay(sock, listen); err != nil {
		fmt.Fprintln(os.Stderr, "proxy-relay:", err)
		return 1
	}
	return 0
}

const relayListen = "127.0.0.1:19201"

// RelayListen is the loopback address the tool shell's relay binds (the jail's own lo, empty except this).
const RelayListen = relayListen

// Relay accepts TCP on listen and splices to sock until the listener fails (the process is killed with the shell).
func Relay(sock, listen string) error {
	if sock == "" || listen == "" {
		return errors.New("proxy-relay: unix socket and listen address required")
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go relayOne(c, sock)
	}
}

func relayOne(c net.Conn, sock string) {
	defer c.Close()
	u, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return
	}
	defer u.Close()
	splice(c, u)
}
