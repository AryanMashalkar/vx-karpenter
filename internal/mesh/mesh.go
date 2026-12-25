// Package mesh lets a pod that is a virtax machine reach the cluster's Services. Such a machine has no kube-proxy, so
// an agent inside it takes connections to Service addresses and sends them through a relay on a real node, where
// kube-proxy does.
package mesh

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"time"
)

const wait = 10 * time.Second

const (
	RelayPort = 15002           // where the relay listens on its node
	TokenEnv  = "VX_MESH_TOKEN" // how an agent is told the token
	// WatchTokenEnv is how a watcher is told what vx-kubelet shows it.
	WatchTokenEnv = "VX_WATCH_TOKEN"
)

// Token is what an agent shows the relay, derived from virtax's API key so that neither needs configuring.
func Token(apiKey string) string { return derive(apiKey, "vx-mesh") }

// WatchToken is what vx-kubelet shows a watcher. It is another than Token, and is never put in a pod machine: every
// pod machine can read Token.
func WatchToken(apiKey string) string { return derive(apiKey, "vx-watch") }

func derive(apiKey, purpose string) string {
	h := hmac.New(sha256.New, []byte(apiKey))
	h.Write([]byte(purpose))
	return hex.EncodeToString(h.Sum(nil))
}

// ResolvConf is the /etc/resolv.conf of a pod of the namespace.
func ResolvConf(dns, namespace string) string {
	return fmt.Sprintf("nameserver %s\nsearch %s.svc.cluster.local svc.cluster.local cluster.local\noptions ndots:5\n", dns, namespace)
}

// Relay runs on a real node and connects agents to Service addresses.
type Relay struct {
	Token   string
	Allowed *net.IPNet // the cluster's Service addresses; nothing else is dialled
}

// Serve takes agents' connections until the listener is closed.
func (r *Relay) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go r.serve(c)
	}
}

// A connection starts with a line "token address:port"; what follows is for the address.
func (r *Relay) serve(c net.Conn) {
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(wait))
	from := bufio.NewReaderSize(c, 512)
	line, err := from.ReadSlice('\n')
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	token, address, ok := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
	if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(r.Token)) != 1 {
		return
	}
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !r.Allowed.Contains(ip) {
		log.Printf("relay: refused %s", address)
		return
	}
	to, err := net.DialTimeout("tcp", address, wait)
	if err != nil {
		log.Printf("relay: %v", err)
		return
	}
	defer to.Close()
	join(c, from, to)
}

// join copies both ways until both sides have said they are done.
func join(a net.Conn, fromA io.Reader, b net.Conn) {
	done := make(chan struct{})
	go func() {
		io.Copy(b, fromA)
		closeWrite(b)
		close(done)
	}()
	io.Copy(a, b)
	closeWrite(a)
	<-done
}

func closeWrite(c net.Conn) {
	if t, ok := c.(interface{ CloseWrite() error }); ok {
		t.CloseWrite()
	} else {
		c.Close()
	}
}

// Agent runs inside a pod's machine.
type Agent struct {
	Relay, Token string
	// Original says where a connection that was redirected to the agent was going.
	Original func(net.Conn) (string, error)
}

func (a *Agent) through(address string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", a.Relay, wait)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(c, "%s %s\n", a.Token, address); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// ServeTCP sends each redirected connection on through the relay.
func (a *Agent) ServeTCP(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer c.Close()
			address, err := a.Original(c)
			if err != nil {
				log.Printf("agent: %v", err)
				return
			}
			to, err := a.through(address)
			if err != nil {
				log.Printf("agent: %v", err)
				return
			}
			defer to.Close()
			join(c, c, to)
		}()
	}
}

// ServeDNS takes queries over UDP and asks the cluster's name server over TCP, which the relay can carry.
func (a *Agent) ServeDNS(c net.PacketConn, server string) error {
	buffer := make([]byte, 65535)
	for {
		n, from, err := c.ReadFrom(buffer)
		if err != nil {
			return err
		}
		query := append([]byte(nil), buffer[:n]...)
		go func() {
			answer, err := a.ask(server, query)
			if err != nil {
				log.Printf("agent: name query: %v", err)
				return
			}
			c.WriteTo(answer, from)
		}()
	}
}

// ask sends one query as DNS over TCP does: its length in two bytes, then the query.
func (a *Agent) ask(server string, query []byte) ([]byte, error) {
	to, err := a.through(server)
	if err != nil {
		return nil, err
	}
	defer to.Close()
	to.SetDeadline(time.Now().Add(wait))
	if _, err := to.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query...)); err != nil {
		return nil, err
	}
	var n uint16
	if err := binary.Read(to, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	answer := make([]byte, n)
	_, err = io.ReadFull(to, answer)
	return answer, err
}
