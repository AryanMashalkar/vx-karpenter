package virtax

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc"

	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
)

// cat echoes what is typed, says "bad" as an error, and ends with the code its command names.
func (podInside) Exec(s grpc.BidiStreamingServer[insidepb.ExecRequest, insidepb.Written]) error {
	first, err := s.Recv()
	if err != nil {
		return err
	}
	for {
		r, err := s.Recv()
		if err != nil || r.GetTyped().GetEnd() {
			break
		}
		s.Send(&insidepb.Written{Written: &insidepb.Written_Output{Output: r.GetTyped().GetBytes()}})
	}
	s.Send(&insidepb.Written{Written: &insidepb.Written_Errors{Errors: []byte("bad")}})
	code := int32(len(first.GetStart().GetExec().GetCommand()))
	return s.Send(&insidepb.Written{Written: &insidepb.Written_Exited{Exited: &insidepb.Exited{Exited: &insidepb.Exited_Code{Code: code}}}})
}

func TestExecCarriesTheStreamsAndTheExitCode(t *testing.T) {
	m := &podMachines{listed: machines("p")}
	var out, errs bytes.Buffer
	code, err := dialPods(t, &podDisks{}, m).Exec(context.Background(), "p", Command{
		Args: []string{"a", "b", "c"}, Stdin: strings.NewReader("hello"), Stdout: &out, Stderr: &errs})
	if err != nil || code != 3 || out.String() != "hello" || errs.String() != "bad" {
		t.Fatalf("%d %v %q %q", code, err, out.String(), errs.String())
	}
}

func TestExecWithoutInputEndsIt(t *testing.T) {
	m := &podMachines{listed: machines("p")}
	code, err := dialPods(t, &podDisks{}, m).Exec(context.Background(), "p", Command{Args: []string{"a"}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil || code != 1 {
		t.Fatal(code, err)
	}
}
