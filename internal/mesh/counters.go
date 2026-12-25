package mesh

import (
	"net"
	"slices"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

// NewCounters counts with one nftables rule for each address, where packets are forwarded or sent by this node: after
// kube-proxy has changed a Service's address to a pod's.
func NewCounters() Counters { return &counters{last: map[string]uint64{}} }

type counters struct {
	addresses []string
	table     *nftables.Table
	chains    []*nftables.Chain
	last      map[string]uint64 // packets, by address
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
		if err != nil {
			return nil, err
		}
		for _, r := range rules {
			for _, e := range r.Exprs {
				if count, ok := e.(*expr.Counter); ok {
					total[string(r.UserData)] += count.Packets
				}
			}
		}
	}
	var seen []string
	for a, packets := range total {
		if packets > n.last[a] {
			seen = append(seen, a)
		}
		n.last[a] = packets
	}
	slices.Sort(seen)
	return seen, nil
}
