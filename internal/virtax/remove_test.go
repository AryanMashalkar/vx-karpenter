package virtax

import (
	"context"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// hibernating is one pod machine that goes through phases as virtax's does.
type hibernating struct {
	cmachine.UnimplementedMachineServer
	phase, wanted machine.Phase
	dozes         int // lists until a machine being hibernated is
	stuck         bool
	asked         []string
}

func (h *hibernating) List(context.Context, *cmachine.ListRequest) (*cmachine.ListAnswer, error) {
	if h.wanted == machine.Phase_PHASE_HIBERNATED && h.phase == machine.Phase_PHASE_RUNNING {
		if h.dozes--; h.dozes < 0 {
			h.phase = machine.Phase_PHASE_HIBERNATED
		}
	}
	return &cmachine.ListAnswer{Machines: []*cluster.Placed{{Id: "mch_1", Name: "p", Phase: h.phase, Wanted: h.wanted, Labels: map[string]string{PodOwner: "test"}}}}, nil
}
func (h *hibernating) Wake(context.Context, *cmachine.WakeRequest) (*cluster.Wanted, error) {
	if h.phase != machine.Phase_PHASE_HIBERNATED || h.stuck {
		return nil, status.Error(codes.FailedPrecondition, "not hibernated")
	}
	h.asked = append(h.asked, "wake")
	h.phase, h.wanted = machine.Phase_PHASE_RUNNING, machine.Phase_PHASE_RUNNING
	return &cluster.Wanted{}, nil
}
func (h *hibernating) Stop(_ context.Context, r *cmachine.StopRequest) (*cluster.Wanted, error) {
	what := "stop while " + h.phase.String()
	if r.GetForce() {
		what = "forced " + what
	}
	h.asked = append(h.asked, what)
	return &cluster.Wanted{}, nil
}
func (h *hibernating) Remove(context.Context, *cmachine.RemoveRequest) (*cmachine.RemoveAnswer, error) {
	return &cmachine.RemoveAnswer{}, nil
}

func removing(t *testing.T, h *hibernating) *Client {
	return serve(t, func(s *grpc.Server) {
		cmachine.RegisterMachineServer(s, h)
		diskpb.RegisterDiskServer(s, &podDisks{})
	})
}

// virtax's Stop of a hibernated machine throws its memory away: no SIGTERM, and what a volume had not been written
// yet is lost.
func TestASleepingPodIsWokenBeforeItIsAskedToStop(t *testing.T) {
	running, asleep := machine.Phase_PHASE_RUNNING, machine.Phase_PHASE_HIBERNATED
	for name, h := range map[string]*hibernating{
		"asleep":         {phase: asleep, wanted: asleep},
		"going to sleep": {phase: running, wanted: asleep, dozes: 3},
	} {
		t.Run(name, func(t *testing.T) {
			if err := removing(t, h).Delete(context.Background(), "p", time.Second); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(h.asked, []string{"wake", "stop while PHASE_RUNNING"}) {
				t.Fatal(h.asked)
			}
		})
	}
}

func TestAPodThatCannotBeWokenIsNotStoppedSoThatItsMemoryIsKept(t *testing.T) {
	h := &hibernating{phase: machine.Phase_PHASE_HIBERNATED, wanted: machine.Phase_PHASE_HIBERNATED, stuck: true}
	c := removing(t, h)
	c.wakeLongest = 20 * time.Millisecond
	if err := c.Delete(context.Background(), "p", time.Second); err == nil || len(h.asked) != 0 {
		t.Fatal(err, h.asked)
	}
}

func TestAForcedRemovalDoesNotWake(t *testing.T) {
	h := &hibernating{phase: machine.Phase_PHASE_HIBERNATED, wanted: machine.Phase_PHASE_HIBERNATED}
	if err := removing(t, h).Discard(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.asked, []string{"forced stop while PHASE_HIBERNATED"}) {
		t.Fatal(h.asked)
	}
}
