package mesh

import (
	"encoding/binary"
	"fmt"
	"net"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

// Redirect sends this machine's own TCP connections to Service addresses, and its queries to the cluster's name
// server, to the agent's ports on this machine.
func Redirect(serviceCIDR, dns string, tcpPort, dnsPort uint16) error {
	_, services, err := net.ParseCIDR(serviceCIDR)
	if err != nil {
		return err
	}
	server := net.ParseIP(dns).To4()
	if server == nil || services.IP.To4() == nil {
		return fmt.Errorf("Services %s and name server %s must be IPv4", serviceCIDR, dns)
	}
	c := &nftables.Conn{}
	table := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "vxmesh"})
	c.FlushTable(table)
	chain := c.AddChain(&nftables.Chain{Name: "out", Table: table, Type: nftables.ChainTypeNAT,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityNATDest})
	equal := func(data []byte) expr.Any { return &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: data} }
	protocol := func(p byte) []expr.Any {
		return []expr.Any{&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}, equal([]byte{p})}
	}
	to := func(ip net.IP, mask net.IPMask) []expr.Any {
		return []expr.Any{
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask, Xor: make([]byte, 4)},
			equal(ip.To4()),
		}
	}
	redirect := func(port uint16) []expr.Any {
		return []expr.Any{&expr.Immediate{Register: 1, Data: binary.BigEndian.AppendUint16(nil, port)}, &expr.Redir{RegisterProtoMin: 1}}
	}
	add := func(parts ...[]expr.Any) {
		var all []expr.Any
		for _, p := range parts {
			all = append(all, p...)
		}
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: all})
	}
	add(protocol(unix.IPPROTO_UDP), to(server, net.CIDRMask(32, 32)),
		[]expr.Any{&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2}, equal([]byte{0, 53})},
		redirect(dnsPort))
	add(protocol(unix.IPPROTO_TCP), to(services.IP, services.Mask), redirect(tcpPort))
	return c.Flush()
}

// Original says where a redirected connection was going.
func Original(c net.Conn) (string, error) {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return "", fmt.Errorf("%T is not a TCP connection", c)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return "", err
	}
	var address string
	var failed error
	if err := raw.Control(func(fd uintptr) {
		// SO_ORIGINAL_DST answers with a sockaddr_in, which fits in this call's structure.
		a, err := unix.GetsockoptIPv6Mreq(int(fd), unix.IPPROTO_IP, unix.SO_ORIGINAL_DST)
		if err != nil {
			failed = err
			return
		}
		b := a.Multiaddr
		address = net.JoinHostPort(net.IP(b[4:8]).String(), fmt.Sprint(binary.BigEndian.Uint16(b[2:4])))
	}); err != nil {
		return "", err
	}
	return address, failed
}
