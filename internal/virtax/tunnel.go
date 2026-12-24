package virtax

import (
	"context"
	"fmt"
	"net"

	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
)

// Dial connects to a TCP port of the pod's machine, at the address the machine has, through virtax's API: it works
// wherever this program runs. It fails when nothing listens there. ctx bounds the whole life of the connection.
func (c *Client) Dial(ctx context.Context, name, address string, port uint32) (net.Conn, error) {
	id, err := c.pod(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stream, err := c.inside.Tunnel(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	to := &insidepb.Port{Port: port}
	if address != "" {
		to.Address = &address
	}
	// A send that fails says only that the stream ended: Recv says why.
	_ = stream.Send(&insidepb.TunnelRequest{Request: &insidepb.TunnelRequest_Start{Start: &insidepb.TunnelStart{
		Machine: id, To: &insidepb.TunnelStart_Port{Port: to}}}})
	// The answer's headers come once the connection is made. Without them there is only why it was not.
	headers, err := stream.Header()
	if err == nil && headers == nil {
		_, err = stream.Recv()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connecting to port %d of %s: %w", port, name, err)
	}
	ours, theirs := net.Pipe()
	go func() {
		defer theirs.Close()
		for {
			chunk, err := stream.Recv()
			if err != nil {
				return
			}
			if _, err := theirs.Write(chunk.GetBytes()); err != nil {
				return
			}
		}
	}()
	go func() {
		buffer := make([]byte, 32<<10)
		for {
			n, err := theirs.Read(buffer)
			if n > 0 {
				chunk := &insidepb.Chunk{Bytes: append([]byte(nil), buffer[:n]...)}
				if stream.Send(&insidepb.TunnelRequest{Request: &insidepb.TunnelRequest_Chunk{Chunk: chunk}}) != nil {
					return
				}
			}
			if err != nil {
				_ = stream.CloseSend()
				return
			}
		}
	}()
	return &tunnel{Conn: ours, cancel: cancel}, nil
}

type tunnel struct {
	net.Conn
	cancel context.CancelFunc
}

func (t *tunnel) Close() error {
	defer t.cancel()
	return t.Conn.Close()
}
