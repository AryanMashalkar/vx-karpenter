package virtax

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

type napping struct {
	cmachine.UnimplementedMachineServer
	asked []string
}

func (n *napping) List(context.Context, *cmachine.ListRequest) (*cmachine.ListAnswer, error) {
	placed := func(name string, phase, wanted machine.Phase) *cluster.Placed {
		return &cluster.Placed{Id: "mch_" + name, Name: name, Phase: phase, Wanted: wanted, Labels: map[string]string{PodOwner: "test"}}
	}
	return &cmachine.ListAnswer{Machines: []*cluster.Placed{
		placed("up", machine.Phase_PHASE_RUNNING, machine.Phase_PHASE_RUNNING),
		placed("dozing", machine.Phase_PHASE_RUNNING, machine.Phase_PHASE_HIBERNATED),
		placed("asleep", machine.Phase_PHASE_HIBERNATED, machine.Phase_PHASE_HIBERNATED),
		placed("waking", machine.Phase_PHASE_HIBERNATED, machine.Phase_PHASE_RUNNING),
		placed("stopping", machine.Phase_PHASE_HIBERNATED, machine.Phase_PHASE_STOPPED),
	}}, nil
}
func (n *napping) Hibernate(_ context.Context, r *cmachine.HibernateRequest) (*cluster.Wanted, error) {
	n.asked = append(n.asked, "hibernate "+r.Machine)
	return &cluster.Wanted{}, nil
}
func (n *napping) Wake(_ context.Context, r *cmachine.WakeRequest) (*cluster.Wanted, error) {
	n.asked = append(n.asked, "wake "+r.Machine)
	return &cluster.Wanted{}, nil
}

func TestHibernateAndWakeAskByIDAndStatesSayWhoSleeps(t *testing.T) {
	n := &napping{}
	c := serve(t, func(s *grpc.Server) { cmachine.RegisterMachineServer(s, n) })
	ctx := context.Background()
	if err := c.Hibernate(ctx, "up"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wake(ctx, "asleep"); err != nil {
		t.Fatal(err)
	}
	if len(n.asked) != 2 || n.asked[0] != "hibernate mch_up" || n.asked[1] != "wake mch_asleep" {
		t.Fatal(n.asked)
	}
	states, err := c.States(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"up": false, "dozing": true, "asleep": true, "waking": true, "stopping": false}
	for _, s := range states {
		if s.Asleep != want[s.Name] {
			t.Errorf("%s: asleep %v", s.Name, s.Asleep)
		}
	}
}
