package virtax

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"

	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
)

// Size is a terminal's size.
type Size struct{ Columns, Rows uint32 }

// Command is a command to run in a running machine, and where its streams go.
type Command struct {
	Args           []string
	TTY            bool
	Stdin          io.Reader // may be nil
	Stdout, Stderr io.Writer
	Resize         <-chan Size // may be nil
}

// Exec runs the command in the pod's machine and gives its exit code.
func (c *Client) Exec(ctx context.Context, name string, cmd Command) (int, error) {
	id, err := c.pod(ctx, name)
	if err != nil {
		return 0, err
	}
	return c.exec(ctx, id, name, cmd)
}

// exec is Exec for the machine with that id, which errors call name.
func (c *Client) exec(ctx context.Context, id, name string, cmd Command) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.inside.Exec(ctx)
	if err != nil {
		return 0, err
	}
	run := &insidepb.Exec{Command: cmd.Args}
	if cmd.TTY {
		run.Terminal = &insidepb.Terminal{Columns: 80, Rows: 24}
	}
	// Only one goroutine may send at a time.
	var sending sync.Mutex
	send := func(r *insidepb.ExecRequest) error {
		sending.Lock()
		defer sending.Unlock()
		return stream.Send(r)
	}
	typed := func(t *insidepb.Typed) error {
		return send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Typed{Typed: t}})
	}
	// A send that fails says only that the stream ended: Recv says why.
	_ = send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Start{Start: &insidepb.ExecStart{Machine: id, Exec: run}}})
	go func() {
		if cmd.Stdin != nil {
			buffer := make([]byte, 32<<10)
			for {
				n, err := cmd.Stdin.Read(buffer)
				if n > 0 && typed(&insidepb.Typed{Typed: &insidepb.Typed_Bytes{Bytes: slices.Clone(buffer[:n])}}) != nil {
					return
				}
				if err != nil {
					break
				}
			}
		}
		_ = typed(&insidepb.Typed{Typed: &insidepb.Typed_End{End: true}})
	}()
	if cmd.Resize != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case size, ok := <-cmd.Resize:
					if !ok || typed(&insidepb.Typed{Typed: &insidepb.Typed_Resize{Resize: &insidepb.Resize{Columns: size.Columns, Rows: size.Rows}}}) != nil {
						return
					}
				}
			}
		}()
	}
	for {
		w, err := stream.Recv()
		if err != nil {
			return 0, fmt.Errorf("running in %s: %w", name, err)
		}
		switch w := w.GetWritten().(type) {
		case *insidepb.Written_Output:
			_, err = cmd.Stdout.Write(w.Output)
		case *insidepb.Written_Errors:
			_, err = cmd.Stderr.Write(w.Errors)
		case *insidepb.Written_Exited:
			if signal := w.Exited.GetSignal(); signal != "" {
				return 0, fmt.Errorf("the command was ended by %s", signal)
			}
			return int(w.Exited.GetCode()), nil
		}
		if err != nil {
			return 0, err
		}
	}
}
