// vx-karpenter runs Karpenter with virtax as its cloud. "vx-karpenter point" makes the point that nodes are restored
// from.
package main

import (
	"log"
	"os"

	"github.com/samber/lo"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/overlay"
	"sigs.k8s.io/karpenter/pkg/controllers"
	"sigs.k8s.io/karpenter/pkg/controllers/node/health"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/operator"

	"github.com/AryanMashalkar/vx-karpenter/internal/clustername"
	"github.com/AryanMashalkar/vx-karpenter/internal/jointoken"
	"github.com/AryanMashalkar/vx-karpenter/internal/nodeclass"
	"github.com/AryanMashalkar/vx-karpenter/internal/provider"
	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "point" {
		if err := makePoint(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, op := operator.NewOperator()
	cluster := lo.Must(clustername.Get(ctx, os.Getenv("CLUSTER_NAME"), kubernetes.NewForConfigOrDie(op.GetConfig())))
	machines := lo.Must(virtax.Dial(os.Getenv("VIRTAX_API"), os.Getenv("VIRTAX_API_KEY"), cluster, []byte(os.Getenv("VIRTAX_CA"))))
	bare := provider.New(op.GetClient(), machines, lo.Must(jointoken.New(op.GetClient(), op.GetConfig())))
	decorated := overlay.Decorate(bare, op.GetClient(), op.InstanceTypeStore)
	repair := lo.Must(health.NewRepairPolicyMatcher(ctx, decorated))
	clusterState := state.NewCluster(op.Clock, op.GetClient(), decorated, state.WithRepairPolicyMatcher(repair))
	op.WithControllers(ctx, controllers.NewControllers(ctx, op.Manager, op.Clock, op.GetClient(), op.EventRecorder,
		decorated, bare, clusterState, op.InstanceTypeStore, op.PredictionStore)...).
		WithControllers(ctx, nodeclass.New(op.GetClient(), machines)).Start(ctx)
}
