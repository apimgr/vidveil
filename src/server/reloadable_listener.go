// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"net"
	"net/http"
	"sync"
)

type reloadableHTTPListener struct {
	listener   net.Listener
	build      func() *http.Server
	serve      func(*http.Server, net.Listener) error
	register   func(*http.Server)
	unregister func(*http.Server)

	mu      sync.Mutex
	current *httpServerGeneration
	closed  bool
	done    chan error
}

type httpServerGeneration struct {
	server   *http.Server
	listener *generationListener
	mu       sync.Mutex
	retired  bool
	conns    chan net.Conn
	done     chan struct{}
}

type generationListener struct {
	generation *httpServerGeneration
	addr       net.Addr
}

func newReloadableHTTPListener(listener net.Listener, build func() *http.Server, serve func(*http.Server, net.Listener) error, register func(*http.Server), unregister func(*http.Server)) *reloadableHTTPListener {
	return &reloadableHTTPListener{
		listener:   listener,
		build:      build,
		serve:      serve,
		register:   register,
		unregister: unregister,
		done:       make(chan error, 1),
	}
}

func (l *reloadableHTTPListener) Serve() error {
	if err := l.startGeneration(); err != nil {
		return err
	}
	go l.acceptLoop()
	return <-l.done
}

func (l *reloadableHTTPListener) startGeneration() error {
	server := l.build()
	generation := &httpServerGeneration{
		server: server,
		conns:  make(chan net.Conn, 64),
		done:   make(chan struct{}),
	}
	generation.listener = &generationListener{generation: generation, addr: l.listener.Addr()}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return net.ErrClosed
	}
	l.current = generation
	l.mu.Unlock()
	l.register(server)
	go func() {
		_ = l.serve(server, generation.listener)
		generation.retire()
		_ = server.Shutdown(context.Background())
		l.unregister(server)
	}()
	return nil
}

func (l *reloadableHTTPListener) acceptLoop() {
	for {
		conn, err := l.listener.Accept()
		if err != nil {
			l.mu.Lock()
			closed := l.closed
			current := l.current
			l.mu.Unlock()
			if current != nil {
				current.retire()
			}
			if closed {
				l.done <- net.ErrClosed
			} else {
				l.done <- err
			}
			return
		}
		l.mu.Lock()
		current := l.current
		if current == nil || !current.offer(conn) {
			_ = conn.Close()
		}
		l.mu.Unlock()
	}
}

func (l *reloadableHTTPListener) SwapServer() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	old := l.current
	server := l.build()
	if old != nil && old.server.ReadTimeout == server.ReadTimeout && old.server.WriteTimeout == server.WriteTimeout && old.server.ReadHeaderTimeout == server.ReadHeaderTimeout && old.server.IdleTimeout == server.IdleTimeout {
		l.mu.Unlock()
		return
	}
	next := &httpServerGeneration{
		server: server,
		conns:  make(chan net.Conn, 64),
		done:   make(chan struct{}),
	}
	next.listener = &generationListener{generation: next, addr: l.listener.Addr()}
	l.current = next
	l.register(server)
	go func() {
		_ = l.serve(server, next.listener)
		next.retire()
		_ = server.Shutdown(context.Background())
		l.unregister(server)
	}()
	if old != nil {
		old.retire()
	}
	l.mu.Unlock()
}

func (l *reloadableHTTPListener) Shutdown() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	current := l.current
	l.mu.Unlock()
	_ = l.listener.Close()
	if current != nil {
		current.retire()
	}
}

func (g *httpServerGeneration) offer(conn net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.retired {
		return false
	}
	g.conns <- conn
	return true
}

func (g *httpServerGeneration) retire() {
	g.mu.Lock()
	if g.retired {
		g.mu.Unlock()
		return
	}
	g.retired = true
	close(g.done)
	g.mu.Unlock()
	_ = g.listener.Close()
	for {
		select {
		case conn := <-g.conns:
			_ = conn.Close()
		default:
			return
		}
	}
}

func (l *generationListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.generation.conns:
		return conn, nil
	case <-l.generation.done:
		return nil, net.ErrClosed
	}
}

func (l *generationListener) Close() error {
	l.generation.retire()
	return nil
}

func (l *generationListener) Addr() net.Addr { return l.addr }

func (s *Server) addReloadableListener(listener *reloadableHTTPListener) {
	s.serversMu.Lock()
	s.reloadableListeners = append(s.reloadableListeners, listener)
	s.serversMu.Unlock()
}
