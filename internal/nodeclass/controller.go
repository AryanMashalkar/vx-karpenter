// Package nodeclass says whether a VirtaxNodeClass can be used: Karpenter makes nodes only of a class that is Ready.
package nodeclass

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
	"github.com/AryanMashalkar/vx-karpenter/pkg/apis/v1alpha1"
)

// A point or network can be removed at any time, and nothing tells of it, so each class is looked at again.
const again, soon = time.Minute, 5 * time.Second

// Cloud says what is wrong with a point or a network: a *virtax.Unusable when something is, and any other error when
// it cannot tell.
type Cloud interface {
	CheckPoint(ctx context.Context, point string) error
	CheckNetwork(ctx context.Context, network string) error
}

type Controller struct {
	kube  client.Client
	cloud Cloud
}

func New(kube client.Client, cloud Cloud) *Controller { return &Controller{kube: kube, cloud: cloud} }

func (c *Controller) Reconcile(ctx context.Context, class *v1alpha1.VirtaxNodeClass) (reconcile.Result, error) {
	stored := class.DeepCopyObject().(*v1alpha1.VirtaxNodeClass)
	checks := map[string]error{
		v1alpha1.ConditionPointReady:   c.cloud.CheckPoint(ctx, class.Spec.Point),
		v1alpha1.ConditionNetworkReady: c.cloud.CheckNetwork(ctx, class.Spec.Network),
	}
	next := again
	conditions := class.StatusConditions()
	for condition, err := range checks {
		var wrong *virtax.Unusable
		switch {
		case err == nil:
			conditions.SetTrue(condition)
		case errors.As(err, &wrong):
			conditions.SetFalse(condition, wrong.Reason, wrong.Message)
			next = soon
		default:
			// Nothing is known: what was said before stands, so that virtax out of reach for a moment stops nothing.
			return reconcile.Result{}, fmt.Errorf("checking node class %s: %w", class.Name, err)
		}
	}
	if !equality.Semantic.DeepEqual(stored.Status, class.Status) {
		if err := c.kube.Status().Patch(ctx, class, client.MergeFromWithOptions(stored, client.MergeFromWithOptimisticLock{})); err != nil {
			return reconcile.Result{}, client.IgnoreNotFound(err)
		}
	}
	return reconcile.Result{RequeueAfter: next}, nil
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).Named("nodeclass.status").For(&v1alpha1.VirtaxNodeClass{}).
		Complete(reconcile.AsReconciler(m.GetClient(), c))
}
