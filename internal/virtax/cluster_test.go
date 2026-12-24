package virtax

import (
	"context"
	"errors"
	"testing"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// Two clusters may be given one CLUSTER_NAME. The kube-system namespace's UID still tells their pods apart.
func TestAnotherClustersPodsAreNeverCollectedThoughItHasTheSameName(t *testing.T) {
	ours := map[string]string{ClusterUID: "uid-a", "uid": "1"}
	theirs := map[string]string{ClusterUID: "uid-b", "uid": "2"}
	unlabelled := map[string]string{"uid": "3"}
	d := &podDisks{existing: []*machine.Disk{
		{Id: "dsk_a", Name: "a-boot", Labels: ours}, {Id: "dsk_b", Name: "b-boot", Labels: theirs}, {Id: "dsk_c", Name: "c-boot", Labels: unlabelled},
	}}
	m := &podMachines{listed: []*cluster.Placed{{Id: "mch_a", Name: "a", Labels: ours}, {Id: "mch_b", Name: "b", Labels: theirs}, {Id: "mch_c", Name: "c", Labels: unlabelled}}}
	c := dialPods(t, d, m)
	c.ClusterUID = "uid-a"
	ctx := context.Background()

	owned, err := c.Owned(ctx)
	if err != nil || len(owned) != 1 || owned["a"] != "1" {
		t.Fatal(owned, err)
	}
	states, err := c.States(ctx)
	if err != nil || len(states) != 2 || states[0].Name != "a" || !states[0].Ours || states[1].Name != "c" || states[1].Ours {
		t.Fatalf("%+v %v", states, err)
	}
	d.existing = []*machine.Disk{{Id: "dsk_b", Name: "b-boot", Labels: theirs}}
	m.listed = []*cluster.Placed{{Id: "mch_b", Name: "b", Labels: theirs}}
	if err := c.Delete(ctx, "b", 0); !errors.Is(err, ErrNotFound) || len(m.forced) != 0 || len(d.removed) != 0 {
		t.Fatal(err, m.forced, d.removed)
	}
}

func TestPodMachinesAndDisksSayWhichClusterMadeThem(t *testing.T) {
	d, m := &podDisks{}, &podMachines{}
	c := dialPods(t, d, m)
	c.ClusterUID = "uid-a"
	err := c.Run(context.Background(), Workload{Name: "p", Image: "x", CPUs: 1, Memory: 256 << 20, Restart: Always, Network: "n",
		Labels: map[string]string{ClusterUID: "forged"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.created.GetDescribed().GetLabels().GetLabels()[ClusterUID]; got != "uid-a" || d.uid != "uid-a" {
		t.Fatal(got, d.uid)
	}
}
