// vx-mesh connects pods that are virtax machines to the cluster's Services. "relay" runs on a real node; "agent" is put
// in each pod's machine by vx-kubelet. "watch" runs on every real node and tells vx-kubelet which pods were sent
// something, so that sleeping ones are woken. See internal/mesh.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"

	"github.com/AryanMashalkar/vx-karpenter/internal/mesh"
)

const tcpPort, dnsPort = 15001, 15053

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: vx-mesh relay|agent|watch")
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	services := flags.String("services", "10.43.0.0/16", "the cluster's Service addresses")
	relay := flags.String("relay", "", "agent: the relay's address")
	dns := flags.String("dns", "", "agent: the cluster's name server")
	namespace := flags.String("namespace", "default", "agent: the pod's namespace")
	flags.Parse(os.Args[2:])
	var err error
	switch os.Args[1] {
	case "watch":
		err = serveWatch()
	case "relay":
		err = serveRelay(*services)
	case "agent":
		err = serveAgent(*relay, *services, *dns, *namespace)
	default:
		err = fmt.Errorf("no such command: %s", os.Args[1])
	}
	log.Fatal(err)
}

func serveRelay(services string) error {
	_, allowed, err := net.ParseCIDR(services)
	if err != nil {
		return err
	}
	token := os.Getenv(mesh.TokenEnv)
	if token == "" {
		return fmt.Errorf("%s is not set", mesh.TokenEnv)
	}
	address, err := nodeAddress(os.Getenv("HOST_IP"), mesh.RelayPort)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	return (&mesh.Relay{Token: token, Allowed: allowed}).Serve(l)
}

func serveWatch() error {
	token := os.Getenv(mesh.WatchTokenEnv)
	if token == "" {
		return fmt.Errorf("%s is not set", mesh.WatchTokenEnv)
	}
	address, err := nodeAddress(os.Getenv("HOST_IP"), mesh.WatchPort)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	return (&mesh.Watcher{Token: token, Counters: mesh.NewCounters()}).Serve(l)
}

// nodeAddress is the node's own address, at which the relay and watcher are reached. They are on the node's network:
// listening on every address would also open them to whatever reaches the node from outside.
func nodeAddress(host string, port int) (string, error) {
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		return "", fmt.Errorf("HOST_IP %q is not the node's address", host)
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func serveAgent(relay, services, dns, namespace string) error {
	// vx-kubelet runs this again from time to time, which one already serving as asked answers for.
	running, err := mesh.Replace(os.Args, os.Getenv(mesh.TokenEnv))
	if err != nil {
		return err
	}
	if running {
		// A machine restored from a point writes its own resolv.conf over ours as it comes up.
		if err := resolv(dns, namespace); err != nil {
			return err
		}
		fmt.Println("ready")
		os.Exit(0)
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(tcpPort))
	if err != nil {
		return err
	}
	udp, err := net.ListenPacket("udp", "127.0.0.1:"+strconv.Itoa(dnsPort))
	if err != nil {
		return err
	}
	if err := mesh.Redirect(services, dns, tcpPort, dnsPort); err != nil {
		return fmt.Errorf("redirecting: %w", err)
	}
	if err := resolv(dns, namespace); err != nil {
		return err
	}
	agent := &mesh.Agent{Relay: relay, Token: os.Getenv(mesh.TokenEnv), Original: mesh.Original}
	failed := make(chan error, 2)
	go func() { failed <- agent.ServeTCP(tcp) }()
	go func() { failed <- agent.ServeDNS(udp, net.JoinHostPort(dns, "53")) }()
	fmt.Println("ready")
	return <-failed
}

// resolv has the machine ask the cluster's name server.
func resolv(dns, namespace string) error {
	if err := os.MkdirAll("/etc", 0o755); err != nil {
		return err
	}
	return os.WriteFile("/etc/resolv.conf", []byte(mesh.ResolvConf(dns, namespace)), 0o644)
}
