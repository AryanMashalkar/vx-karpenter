package mesh

import (
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

// NewCounters counts with one nftables rule for each address, where packets are forwarded or sent by this node: after
// kube-proxy has changed a Service's address to a pod's. Connections open to an address, as the node's connection
// tracking has them, count too: a request that is being worked on sends nothing.
func NewCounters() Counters { return &counters{last: map[string]uint64{}, every: time.Second} }

type counters struct {
	addresses []string
	table     *nftables.Table
	chains    []*nftables.Chain
	last      map[string]uint64 // packets, by address

	// The connection table is read this often, not at every Beat.
	every time.Duration
	read  time.Time
	open  map[string]bool // addresses with a connection open
}

func (n *counters) Watch(addresses []string) error {
	var wanted []string
	for _, a := range addresses {
		if net.ParseIP(a).To4() != nil {
			wanted = append(wanted, a)
		}
	}
	slices.Sort(wanted)
	wanted = slices.Compact(wanted)
	if n.table != nil && slices.Equal(wanted, n.addresses) {
		return nil
	}
	c := &nftables.Conn{}
	table := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "vxwatch"})
	c.FlushTable(table)
	var chains []*nftables.Chain
	for name, hook := range map[string]*nftables.ChainHook{"forward": nftables.ChainHookForward, "output": nftables.ChainHookOutput} {
		// Ahead of the rules that accept or drop.
		chain := c.AddChain(&nftables.Chain{Name: name, Table: table, Type: nftables.ChainTypeFilter, Hooknum: hook,
			Priority: nftables.ChainPriorityRef(-10)})
		chains = append(chains, chain)
		for _, a := range wanted {
			c.AddRule(&nftables.Rule{Table: table, Chain: chain, UserData: []byte(a), Exprs: []expr.Any{
				&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
				&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: net.ParseIP(a).To4()},
				&expr.Counter{},
			}})
		}
	}
	if err := c.Flush(); err != nil {
		return err
	}
	// The new rules count from nothing.
	n.table, n.chains, n.addresses, n.last = table, chains, wanted, map[string]uint64{}
	return nil
}

func (n *counters) Seen() ([]string, error) {
	if n.table == nil {
		return nil, nil
	}
	c := &nftables.Conn{}
	total := map[string]uint64{}
	for _, chain := range n.chains {
		rules, err := c.GetRules(n.table, chain)
		// The rules are gone, as after a firewall was reloaded: the next Watch makes them again.
		if err != nil || len(rules) != len(n.addresses) {
			n.table = nil
			return nil, nil
		}
		for _, r := range rules {
			for _, e := range r.Exprs {
				if count, ok := e.(*expr.Counter); ok {
					total[string(r.UserData)] += count.Packets
				}
			}
		}
	}
	if time.Since(n.read) >= n.every {
		open, err := established()
		if err != nil {
			// Without it a request that takes long would be taken for idleness: nothing may then sleep.
			return nil, fmt.Errorf("reading the connections: %w", err)
		}
		n.open, n.read = open, time.Now()
	}
	var seen []string
	for a, packets := range total {
		if packets > n.last[a] || n.open[a] {
			seen = append(seen, a)
		}
		n.last[a] = packets
	}
	slices.Sort(seen)
	return seen, nil
}
