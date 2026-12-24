package mesh

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

// Run in a network namespace of its own: unshare -n env MESH_NETNS=1 go test ./internal/mesh
func TestRedirectedConnectionsAndQueriesReachTheAgent(t *testing.T) {
	if os.Getenv("MESH_NETNS") == "" {
		t.Skip("needs a network namespace of its own")
	}
	for _, args := range [][]string{{"link", "set", "lo", "up"}, {"route", "add", "default", "dev", "lo", "src", "127.0.0.1"}} {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	destination := echo(t)
	tcp := listen(t)
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	_, port, _ := net.SplitHostPort(tcp.Addr().String())
	tcpPort, _ := strconv.Atoi(port)
	if err := Redirect("10.43.0.0/16", "10.43.0.10", uint16(tcpPort), uint16(udp.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		t.Fatal(err)
	}

	// The connection is for a Service address; the relay here sends it to the echo server.
	asked := make(chan string, 1)
	a := &Agent{Relay: relay(t, "s", "127.0.0.0/8"), Token: "s", Original: func(c net.Conn) (string, error) {
		address, err := Original(c)
		asked <- address
		return destination, err
	}}
	go a.ServeTCP(tcp)
	if got := say(t, "10.43.7.7:5432"); got != "echo hi\n" {
		t.Fatalf("%q", got)
	}
	if got := <-asked; got != "10.43.7.7:5432" {
		t.Fatalf("was going to %q", got)
	}

	go func() {
		b := make([]byte, 100)
		n, from, err := udp.ReadFrom(b)
		if err == nil {
			udp.WriteTo(append([]byte("got "), b[:n]...), from)
		}
	}()
	c, err := net.Dial("udp", "10.43.0.10:53")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("q"))
	b := make([]byte, 100)
	n, err := c.Read(b)
	if err != nil || string(b[:n]) != "got q" {
		t.Fatalf("%q %v", b[:n], err)
	}
}
