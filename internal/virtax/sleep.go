package virtax

import (
	"context"
	"fmt"

	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
)

// Hibernate has the pod machine of that name saved and its memory and processors given back. It returns once that is
// asked, not once it is done.
func (c *Client) Hibernate(ctx context.Context, name string) error {
	id, err := c.pod(ctx, name)
	if err != nil {
		return err
	}
	if _, err := c.machines.Hibernate(ctx, &cmachine.HibernateRequest{Machine: id}); err != nil {
		return fmt.Errorf("hibernating %s: %w", name, err)
	}
	return nil
}

// Wake has the hibernated pod machine of that name run again. virtax refuses it for a machine that is not yet, or no
// longer, hibernated.
func (c *Client) Wake(ctx context.Context, name string) error {
	id, err := c.pod(ctx, name)
	if err != nil {
		return err
	}
	if _, err := c.machines.Wake(ctx, &cmachine.WakeRequest{Machine: id}); err != nil {
		return fmt.Errorf("waking %s: %w", name, err)
	}
	return nil
}
