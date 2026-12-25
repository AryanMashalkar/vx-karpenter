package mesh

import (
	"net"

	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// From linux/netfilter/nfnetlink_conntrack.h and nf_conntrack_tcp.h.
const (
	ctMessageGet  = 1
	ctaTupleReply = 2
	ctaProtoinfo  = 4
	ctaTupleIP    = 1
	ctaIPv4Source = 1
	ctaTCP        = 1
	ctaTCPState   = 1
	// Established, and one side done: the other may still be answering.
	tcpEstablished, tcpFinWait, tcpCloseWait = 3, 4, 5
)

// established gives the addresses that have a TCP connection open to them, from the kernel's connection tracking.
// They are where the replies come from: a Service's address is by then a pod's.
func established() (map[string]bool, error) {
	c, err := netlink.Dial(unix.NETLINK_NETFILTER, nil)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	messages, err := c.Execute(netlink.Message{
		Header: netlink.Header{Type: netlink.HeaderType(unix.NFNL_SUBSYS_CTNETLINK<<8 | ctMessageGet), Flags: netlink.Request | netlink.Dump},
		Data:   []byte{unix.AF_INET, unix.NFNETLINK_V0, 0, 0},
	})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, m := range messages {
		if address, ok := openTo(m.Data); ok {
			out[address] = true
		}
	}
	return out, nil
}

// openTo reads one tracked connection: the address it is open to, if it is an open TCP connection.
func openTo(data []byte) (string, bool) {
	// A struct nfgenmsg comes before the attributes.
	if len(data) < 4 {
		return "", false
	}
	ad, err := netlink.NewAttributeDecoder(data[4:])
	if err != nil {
		return "", false
	}
	var source net.IP
	var state uint8
	// within decodes the attribute of that type inside the one at hand.
	within := func(want uint16, f func(*netlink.AttributeDecoder)) func(*netlink.AttributeDecoder) error {
		return func(inner *netlink.AttributeDecoder) error {
			for inner.Next() {
				if inner.Type() == want {
					f(inner)
				}
			}
			return nil
		}
	}
	for ad.Next() {
		switch ad.Type() {
		case ctaTupleReply:
			ad.Nested(within(ctaTupleIP, func(ip *netlink.AttributeDecoder) {
				ip.Nested(within(ctaIPv4Source, func(a *netlink.AttributeDecoder) { source = net.IP(a.Bytes()) }))
			}))
		case ctaProtoinfo:
			ad.Nested(within(ctaTCP, func(tcp *netlink.AttributeDecoder) {
				tcp.Nested(within(ctaTCPState, func(s *netlink.AttributeDecoder) { state = s.Uint8() }))
			}))
		}
	}
	open := state == tcpEstablished || state == tcpFinWait || state == tcpCloseWait
	if ad.Err() != nil || len(source) != net.IPv4len || !open {
		return "", false
	}
	return source.String(), true
}
