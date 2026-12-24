package virtax

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
)

// Join puts the program in the pod's machine, unless it is there, runs it, and returns once it has written "ready".
// It may be called again: a program that goes on running is left to say for itself whether it already does.
func (c *Client) Join(ctx context.Context, name string, program []byte, args []string, env map[string]string) error {
	id, err := c.pod(ctx, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Named for what it holds, so that another program is another file.
	file := fmt.Sprintf("/.vx-mesh-%.6x", sha256.Sum256(program))
	if found, err := c.files.Stat(ctx, &fspb.StatRequest{Machine: id, Path: []byte(file)}); err != nil || found.GetSize() != uint64(len(program)) {
		if err := c.put(ctx, id, file, program); err != nil {
			return fmt.Errorf("writing %s to %s: %w", file, name, err)
		}
	}
	stream, err := c.inside.Exec(ctx)
	if err != nil {
		return err
	}
	keep := true
	run := &insidepb.Exec{Command: append([]string{file}, args...), Env: env, Keep: &keep}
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

// put writes the program, to be run, into the machine.
func (c *Client) put(ctx context.Context, id, path string, program []byte) error {
	write, err := c.files.Write(ctx)
	if err != nil {
		return err
	}
	mode, size := uint32(0o755), uint64(len(program))
	// A send that fails says only that the stream ended: CloseAndRecv says why.
	_ = write.Send(&fspb.WriteRequest{Request: &fspb.WriteRequest_Start{Start: &fspb.WriteStart{Machine: id, Path: []byte(path), Mode: &mode, Size: &size}}})
	for rest := program; len(rest) > 0; {
		n := min(len(rest), 64<<10)
		if write.Send(&fspb.WriteRequest{Request: &fspb.WriteRequest_Chunk{Chunk: &fspb.Chunk{Bytes: rest[:n]}}}) != nil {
			break
		}
		rest = rest[n:]
	}
	_, err = write.CloseAndRecv()
	return err
}
