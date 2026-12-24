package virtax

import (
	"bytes"
	"context"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"

	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
)

func TestJoinPutsTheAgentInTheMachineAndLeavesItRunning(t *testing.T) {
	var written fsWritten
	var started startedExec
	c := dialJoin(t, &podMachines{listed: machines("p")}, &written, &started)
	program := bytes.Repeat([]byte("x"), 200_000)
	if err := c.Join(context.Background(), "p", program, []string{"agent", "-relay", "r:1"}, map[string]string{"T": "s"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(written.start.GetPath()), "/.vx-mesh-") || written.start.GetMode() != 0o755 || !bytes.Equal(written.content.Bytes(), program) {
		t.Fatal(written.start, written.content.Len())
	}
	run := started.exec
	if !run.GetKeep() || run.GetCommand()[0] != string(written.start.GetPath()) || run.GetCommand()[1] != "agent" || run.GetEnv()["T"] != "s" {
		t.Fatal(run)
	}
}

func TestJoinSaysWhatTheAgentSaidWhenItDoesNotStart(t *testing.T) {
	var written fsWritten
	c := dialJoin(t, &podMachines{listed: machines("p")}, &written, &startedExec{fail: "no nftables"})
	err := c.Join(context.Background(), "p", []byte("x"), nil, nil)
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("no nftables")) {
		t.Fatal(err)
	}
}

type fsWritten struct {
	start   *fspb.WriteStart
	content bytes.Buffer
}

func (f writingFs) Stat(_ context.Context, r *fspb.StatRequest) (*fspb.Entry, error) {
	if start := f.written.start; start == nil || string(start.GetPath()) != string(r.GetPath()) {
		return nil, status.Error(codes.NotFound, "no such file")
	}
	return &fspb.Entry{Size: uint64(f.written.content.Len())}, nil
}

type writingFs struct {
	fspb.UnimplementedFsServer
	written *fsWritten
}

func (f writingFs) Write(s grpc.ClientStreamingServer[fspb.WriteRequest, fspb.Entry]) error {
	for {
		r, err := s.Recv()
		if err != nil {
			break
		}
		if start := r.GetStart(); start != nil {
			f.written.start = start
		}
		f.written.content.Write(r.GetChunk().GetBytes())
	}
	return s.SendAndClose(&fspb.Entry{})
}

type startedExec struct {
	insidepb.UnimplementedInsideServer
	exec *insidepb.Exec
	fail string
}

func (e *startedExec) Exec(s grpc.BidiStreamingServer[insidepb.ExecRequest, insidepb.Written]) error {
	first, err := s.Recv()
	if err != nil {
		return err
	}
	e.exec = first.GetStart().GetExec()
	if e.fail != "" {
		s.Send(&insidepb.Written{Written: &insidepb.Written_Errors{Errors: []byte(e.fail)}})
		return s.Send(&insidepb.Written{Written: &insidepb.Written_Exited{Exited: &insidepb.Exited{Exited: &insidepb.Exited_Code{Code: 1}}}})
	}
	s.Send(&insidepb.Written{Written: &insidepb.Written_Output{Output: []byte("rea")}})
	s.Send(&insidepb.Written{Written: &insidepb.Written_Output{Output: []byte("dy\n")}})
	<-s.Context().Done() // the agent runs on
	return nil
}

func dialJoin(t *testing.T, m *podMachines, w *fsWritten, e *startedExec) *Client {
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	cmachine.RegisterMachineServer(s, m)
	insidepb.RegisterInsideServer(s, e)
	fspb.RegisterFsServer(s, writingFs{written: w})
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	return New(conn, "test")
}

func TestJoiningAgainDoesNotWriteTheAgentAgain(t *testing.T) {
	var written fsWritten
	c := dialJoin(t, &podMachines{listed: machines("p")}, &written, &startedExec{})
	for range 2 {
		if err := c.Join(context.Background(), "p", []byte("program"), []string{"agent"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if written.content.String() != "program" {
		t.Fatalf("%q", written.content.String())
	}
}
