package virtax

import (
	"context"
	"fmt"
	"strings"

	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
)

const agentFile = "/.vx-mesh"

// Join puts the program in the pod's machine, starts it, and returns once it has written "ready". It goes on running.
func (c *Client) Join(ctx context.Context, name string, program []byte, args []string, env map[string]string) error {
	id, err := c.pod(ctx, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	write, err := c.files.Write(ctx)
	if err != nil {
		return err
	}
	mode, size := uint32(0o755), uint64(len(program))
	// A send that fails says only that the stream ended: CloseAndRecv says why.
	_ = write.Send(&fspb.WriteRequest{Request: &fspb.WriteRequest_Start{Start: &fspb.WriteStart{Machine: id, Path: []byte(agentFile), Mode: &mode, Size: &size}}})
	for rest := program; len(rest) > 0; {
		n := min(len(rest), 64<<10)
		if write.Send(&fspb.WriteRequest{Request: &fspb.WriteRequest_Chunk{Chunk: &fspb.Chunk{Bytes: rest[:n]}}}) != nil {
			break
		}
		rest = rest[n:]
	}
	if _, err := write.CloseAndRecv(); err != nil {
		return fmt.Errorf("writing %s to %s: %w", agentFile, name, err)
	}
	stream, err := c.inside.Exec(ctx)
	if err != nil {
		return err
	}
	keep := true
	run := &insidepb.Exec{Command: append([]string{agentFile}, args...), Env: env, Keep: &keep}
	_ = stream.Send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Start{Start: &insidepb.ExecStart{Machine: id, Exec: run}}})
	var said strings.Builder
	for {
		w, err := stream.Recv()
		if err != nil {
			return fmt.Errorf("starting the agent in %s: %w: %s", name, err, said.String())
		}
		switch w := w.GetWritten().(type) {
		case *insidepb.Written_Output:
			said.Write(w.Output)
		case *insidepb.Written_Errors:
			said.Write(w.Errors)
		case *insidepb.Written_Exited:
			return fmt.Errorf("the agent in %s ended: %s", name, said.String())
		}
		if strings.Contains(said.String(), "ready\n") {
			return nil
		}
	}
}
