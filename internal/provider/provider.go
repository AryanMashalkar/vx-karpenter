// Package provider is Karpenter's CloudProvider for virtax: a node is a machine restored from a point.
package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/awslabs/operatorpkg/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/scheduling"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
	"github.com/AryanMashalkar/vx-karpenter/pkg/apis/v1alpha1"
)

// The provider id a node's kubelet is started with is this, then the machine's name, which is its host name.
const providerPrefix = "virtax://"

const zone = "virtax"

// Machines is what the provider needs of virtax.
type Machines interface {
	Shape(ctx context.Context, point string) (virtax.Shape, error)
	Launch(ctx context.Context, name, point, network string, labels map[string]string) (virtax.Machine, error)
	Get(ctx context.Context, name string) (virtax.Machine, error)
	List(ctx context.Context) ([]virtax.Machine, error)
	Terminate(ctx context.Context, name string) error
	Deliver(ctx context.Context, name, path string, content []byte) error
}

// TokenPath is where a restored node waits for the token it joins with.
const TokenPath = "/run/vxk-token"

// Tokens makes a join token that is good for one node, for a short time.
type Tokens interface {
	Mint(ctx context.Context) (string, error)
}

type Provider struct {
	kube     client.Client
	machines Machines
	tokens   Tokens
}

var _ cloudprovider.CloudProvider = (*Provider)(nil)

func New(kube client.Client, machines Machines, tokens Tokens) *Provider {
	return &Provider{kube: kube, machines: machines, tokens: tokens}
}

func (p *Provider) Name() string { return "virtax" }

func (p *Provider) GetSupportedNodeClasses() []status.Object {
	return []status.Object{&v1alpha1.VirtaxNodeClass{}}
}

func (p *Provider) nodeClass(ctx context.Context, name string) (*v1alpha1.VirtaxNodeClass, error) {
	class := &v1alpha1.VirtaxNodeClass{}
	if err := p.kube.Get(ctx, types.NamespacedName{Name: name}, class); err != nil {
		return nil, fmt.Errorf("node class %s: %w", name, err)
	}
	return class, nil
}

// instanceType is the one kind of node a point can give: its own size.
func instanceType(shape virtax.Shape) *cloudprovider.InstanceType {
	name := fmt.Sprintf("virtax-%dc-%dm", shape.CPUs, shape.Memory>>20)
	return &cloudprovider.InstanceType{
		Name: name,
		Requirements: scheduling.NewRequirements(
			scheduling.NewRequirement(corev1.LabelInstanceTypeStable, corev1.NodeSelectorOpIn, name),
			scheduling.NewRequirement(corev1.LabelArchStable, corev1.NodeSelectorOpIn, "amd64"),
			scheduling.NewRequirement(corev1.LabelOSStable, corev1.NodeSelectorOpIn, "linux"),
			scheduling.NewRequirement(corev1.LabelTopologyZone, corev1.NodeSelectorOpIn, zone),
			scheduling.NewRequirement(v1.CapacityTypeLabelKey, corev1.NodeSelectorOpIn, v1.CapacityTypeOnDemand),
		),
		Offerings: cloudprovider.Offerings{{
			Requirements: scheduling.NewRequirements(
				scheduling.NewRequirement(corev1.LabelTopologyZone, corev1.NodeSelectorOpIn, zone),
				scheduling.NewRequirement(v1.CapacityTypeLabelKey, corev1.NodeSelectorOpIn, v1.CapacityTypeOnDemand),
			),
			// A relative price, so that Karpenter prefers the smaller of two points.
			Price:      float64(shape.CPUs) + float64(shape.Memory>>30)/4,
			Available:  true,
			Compatible: true,
		}},
		Capacity: corev1.ResourceList{
			corev1.ResourceCPU:    *resource.NewQuantity(int64(shape.CPUs), resource.DecimalSI),
			corev1.ResourceMemory: *resource.NewQuantity(int64(shape.Memory), resource.BinarySI),
			corev1.ResourcePods:   resource.MustParse("110"),
		},
		// The guest kernel and k3s's own processes.
		Overhead: &cloudprovider.InstanceTypeOverhead{
			KubeReserved:      corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("200Mi")},
			EvictionThreshold: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("100Mi")},
		},
	}
}

func (p *Provider) GetInstanceTypes(ctx context.Context, pool *v1.NodePool) ([]*cloudprovider.InstanceType, error) {
	class, err := p.nodeClass(ctx, pool.Spec.Template.Spec.NodeClassRef.Name)
	if err != nil {
		return nil, err
	}
	shape, err := p.machines.Shape(ctx, class.Spec.Point)
	if err != nil {
		return nil, err
	}
	return []*cloudprovider.InstanceType{instanceType(shape)}, nil
}

func (p *Provider) Create(ctx context.Context, claim *v1.NodeClaim) (*v1.NodeClaim, error) {
	class, err := p.nodeClass(ctx, claim.Spec.NodeClassRef.Name)
	if err != nil {
		return nil, cloudprovider.NewNodeClassNotReadyError(err)
	}
	shape, err := p.machines.Shape(ctx, class.Spec.Point)
	if err != nil {
		return nil, cloudprovider.NewNodeClassNotReadyError(err)
	}
	m, err := p.machines.Launch(ctx, claim.Name, class.Spec.Point, class.Spec.Network, map[string]string{
		virtax.NodePool: claim.Labels[v1.NodePoolLabelKey], virtax.NodeClass: class.Name,
	})
	if err != nil {
		p.abandon(ctx, claim.Name)
		return nil, cloudprovider.NewCreateError(err, "LaunchFailed", "virtax could not make the machine")
	}
	// The point holds no token: the new node is given its own once it runs.
	token, err := p.tokens.Mint(ctx)
	if err == nil {
		err = p.machines.Deliver(ctx, m.Name, TokenPath, []byte(token))
	}
	if err != nil {
		p.abandon(ctx, claim.Name)
		return nil, cloudprovider.NewCreateError(err, "JoinFailed", "the new node was not given its join token")
	}
	it := instanceType(shape)
	out := toClaim(m)
	for _, r := range it.Requirements {
		out.Labels[r.Key] = r.Values()[0]
	}
	out.Status.Capacity = it.Capacity
	out.Status.Allocatable = it.Allocatable()
	return out, nil
}

// abandon removes what was made for a node that will not be one: a claim deleted before it was launched names no
// machine, so nothing would remove it later. It still runs when ctx is what failed.
func (p *Provider) abandon(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := p.machines.Terminate(ctx, name); err != nil && !errors.Is(err, virtax.ErrNotFound) {
		log.FromContext(ctx).Error(err, "a machine may be left", "machine", name)
	}
}

func toClaim(m virtax.Machine) *v1.NodeClaim {
	return &v1.NodeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:              m.Name,
			CreationTimestamp: metav1.Time{Time: m.Made},
			Labels:            map[string]string{v1.NodePoolLabelKey: m.Labels[virtax.NodePool], v1.CapacityTypeLabelKey: v1.CapacityTypeOnDemand},
		},
		Status: v1.NodeClaimStatus{ProviderID: providerPrefix + m.Name, ImageID: m.Labels[virtax.PointID]},
	}
}

func machineName(providerID string) (string, error) {
	name, ok := strings.CutPrefix(providerID, providerPrefix)
	if !ok || name == "" {
		return "", cloudprovider.NewNodeClaimNotFoundError(fmt.Errorf("%q is not a virtax node", providerID))
	}
	return name, nil
}

func notFound(err error) error {
	if errors.Is(err, virtax.ErrNotFound) {
		return cloudprovider.NewNodeClaimNotFoundError(err)
	}
	return err
}

// Delete returns nil while there was something to remove, and NodeClaimNotFoundError once nothing is left.
func (p *Provider) Delete(ctx context.Context, claim *v1.NodeClaim) error {
	name, err := machineName(claim.Status.ProviderID)
	if err != nil {
		return err
	}
	return notFound(p.machines.Terminate(ctx, name))
}

func (p *Provider) Get(ctx context.Context, providerID string) (*v1.NodeClaim, error) {
	name, err := machineName(providerID)
	if err != nil {
		return nil, err
	}
	m, err := p.machines.Get(ctx, name)
	if err != nil {
		return nil, notFound(err)
	}
	return toClaim(m), nil
}

func (p *Provider) List(ctx context.Context) ([]*v1.NodeClaim, error) {
	machines, err := p.machines.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*v1.NodeClaim, len(machines))
	for i, m := range machines {
		out[i] = toClaim(m)
	}
	return out, nil
}

// GetDriftStatus replaces a node whose class now names another point, as after a new node image.
func (p *Provider) GetDriftStatus(ctx context.Context, claim *v1.NodeClaim) (cloudprovider.DriftStatus, error) {
	class, err := p.nodeClass(ctx, claim.Spec.NodeClassRef.Name)
	if err != nil {
		return cloudprovider.NotDrifted, client.IgnoreNotFound(err)
	}
	if claim.Status.ImageID == "" || claim.Status.ImageID == class.Spec.Point {
		return cloudprovider.NotDrifted, nil
	}
	return cloudprovider.DriftStatus{Action: cloudprovider.ReplaceNode, Reason: "PointChanged"}, nil
}

func (p *Provider) Reboot(context.Context, *v1.NodeClaim, string, v1.DisruptionReason) error {
	return cloudprovider.NewNodeRebootNotImplementedError()
}

func (p *Provider) RepairPolicies() []cloudprovider.RepairPolicy {
	after := 10 * time.Minute
	return []cloudprovider.RepairPolicy{
		{ConditionType: corev1.NodeReady, ConditionStatus: corev1.ConditionFalse, TolerationDuration: after, Action: cloudprovider.ReplaceNode},
		{ConditionType: corev1.NodeReady, ConditionStatus: corev1.ConditionUnknown, ReasonRegex: ".*", TolerationDuration: after, Action: cloudprovider.ReplaceNode},
	}
}
