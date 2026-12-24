package mesh

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func listen(t *testing.T) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// echo answers every line with the same line after "echo ".
func echo(t *testing.T) string {
	l := listen(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				io.WriteString(c, "echo "+line)
			}()
		}
	}()
	return l.Addr().String()
}

func relay(t *testing.T, token, cidr string) string {
	l := listen(t)
	_, allowed, _ := net.ParseCIDR(cidr)
	go (&Relay{Token: token, Allowed: allowed}).Serve(l)
	return l.Addr().String()
}

func say(t *testing.T, addr string) string {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c, "hi\n")
	answer, _ := io.ReadAll(c)
	return string(answer)
}

func agent(t *testing.T, relayAddr, token, destination string) string {
	l := listen(t)
	a := &Agent{Relay: relayAddr, Token: token, Original: func(net.Conn) (string, error) { return destination, nil }}
	go a.ServeTCP(l)
	return l.Addr().String()
}

func TestAConnectionReachesItsDestinationThroughTheRelay(t *testing.T) {
	destination := echo(t)
	a := agent(t, relay(t, "secret", "127.0.0.0/8"), "secret", destination)
	if got := say(t, a); got != "echo hi\n" {
		t.Fatalf("%q", got)
	}
}

func TestTheRelayRefusesAWrongTokenAndOtherAddresses(t *testing.T) {
	destination := echo(t)
	if got := say(t, agent(t, relay(t, "secret", "127.0.0.0/8"), "guess", destination)); got != "" {
		t.Fatalf("wrong token answered %q", got)
	}
	if got := say(t, agent(t, relay(t, "secret", "10.43.0.0/16"), "secret", destination)); got != "" {
		t.Fatalf("address outside the Services answered %q", got)
	}
}

func TestADNSQueryIsCarriedOverTCPToTheClusterDNS(t *testing.T) {
	// A name server that reads one length-prefixed query and answers with it reversed.
	l := listen(t)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var n uint16
		binary.Read(c, binary.BigEndian, &n)
		q := make([]byte, n)
		io.ReadFull(c, q)
		for i, j := 0, len(q)-1; i < j; i, j = i+1, j-1 {
			q[i], q[j] = q[j], q[i]
		}
		binary.Write(c, binary.BigEndian, n)
		c.Write(q)
	}()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	go (&Agent{Relay: relay(t, "s", "127.0.0.0/8"), Token: "s"}).ServeDNS(udp, l.Addr().String())
	c, err := net.Dial("udp", udp.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	c.Write([]byte("abc"))
	answer := make([]byte, 100)
	n, err := c.Read(answer)
	if err != nil || string(answer[:n]) != "cba" {
		t.Fatalf("%q %v", answer[:n], err)
	}
}

func TestResolvConfSearchesThePodsNamespaceFirst(t *testing.T) {
	got := ResolvConf("10.43.0.10", "shop")
	want := "nameserver 10.43.0.10\nsearch shop.svc.cluster.local svc.cluster.local cluster.local\noptions ndots:5\n"
	if got != want {
		t.Fatalf("%q", got)
	}
}

func TestTheTokenComesFromTheKeyButDoesNotHoldIt(t *testing.T) {
	a, b := Token("key-1"), Token("key-2")
	if a == b || a != Token("key-1") || len(a) != 64 || strings.Contains(a, "key-1") {
		t.Fatal(a, b)
	}
}
