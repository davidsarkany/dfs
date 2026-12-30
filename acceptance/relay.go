package main

import (
	"io"
	"net"
	"sync"
)

// relay stands between the client and Nginx, and can cut the connections there. Neither side
// knows of it: for both, the other one is suddenly gone.
type relay struct {
	listener net.Listener
	target   string

	mu   sync.Mutex
	open map[*net.TCPConn]bool
}

func startRelay(target string) (*relay, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &relay{listener: listener, target: target, open: map[*net.TCPConn]bool{}}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.pass(client.(*net.TCPConn))
		}
	}()
	return r, nil
}

func (r *relay) address() string { return r.listener.Addr().String() }

func (r *relay) pass(client *net.TCPConn) {
	defer client.Close()
	conn, err := net.Dial("tcp", r.target)
	if err != nil {
		return // the client sees a closed connection
	}
	server := conn.(*net.TCPConn)
	defer server.Close()
	r.mu.Lock()
	r.open[client], r.open[server] = true, true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.open, client)
		delete(r.open, server)
	}()

	done := make(chan bool, 2)
	forward := func(to, from *net.TCPConn) {
		io.Copy(to, from)
		to.CloseWrite()
		done <- true
	}
	go forward(server, client)
	go forward(client, server)
	<-done
	<-done
}

// cut breaks all connections at once and returns how many there were. What is still on its way
// gets lost.
func (r *relay) cut() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for conn := range r.open {
		conn.SetLinger(0) // a reset, not an orderly end
		conn.Close()
	}
	return len(r.open) / 2
}
