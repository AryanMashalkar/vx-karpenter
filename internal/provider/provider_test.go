package provider

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
	"github.com/AryanMashalkar/vx-karpenter/pkg/apis/v1alpha1"
)

type fakeMachines map[string]virtax.Machine

func (f fakeMachines) Shape(context.Context, string) (virtax.Shape, error) {
	return virtax.Shape{CPUs: 2, Memory: 2 << 30}, nil
}
func (f fakeMachines) Launch(_ context.Context, name, point, _ string, labels map[string]string) (virtax.Machine, error) {
	labels[virtax.PointID] = point
	f[name] = virtax.Machine{Name: name, Labels: labels}
	return f[name], nil
}
func (f fakeMachines) Get(_ context.Context, name string) (virtax.Machine, error) {
	m, ok := f[name]
	if !ok {
		return m, virtax.ErrNotFound
	}
	return m, nil
}
func (f fakeMachines) List(context.Context) (out []virtax.Machine, _ error) {
	for _, m := range f {
		out = append(out, m)
	}
	return out, nil
}
func (f fakeMachines) Terminate(_ context.Context, name string) error {
	if _, ok := f[name]; !ok {
		return virtax.ErrNotFound
	}
	delete(f, name)
	return nil
}

var delivered = map[string]string{}

func (f fakeMachines) Deliver(_ context.Context, name, path string, content []byte) error {
	delivered[name+":"+path] = string(content)
	return nil
}

type fakeTokens struct{}

func (fakeTokens) Mint(context.Context) (string, error) { return "secret-token", nil }

// Machines that fail part way, after something has been made.
type failing struct {
	fakeMachines
	launch, deliver error
}

func (f failing) Launch(ctx context.Context, name, point, network string, labels map[string]string) (virtax.Machine, error) {
	m, _ := f.fakeMachines.Launch(ctx, name, point, network, labels)
	return m, f.launch
}
func (f failing) Deliver(context.Context, string, string, []byte) error { return f.deliver }

type noTokens struct{}

func (noTokens) Mint(context.Context) (string, error) { return "", errors.New("no API server") }

func TestANodeThatCannotBeFinishedLeavesNoMachine(t *testing.T) {
	class := &v1alpha1.VirtaxNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.VirtaxNodeClassSpec{Point: "pnt_1", Network: "net_1"}}
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(class).Build()
	claim := &v1.NodeClaim{ObjectMeta: metav1.ObjectMeta{Name: "default-abc"}, Spec: v1.NodeClaimSpec{NodeClassRef: &v1.NodeClassReference{Name: "default"}}}
	broken := errors.New("broken")
	for name, c := range map[string]struct {
		machines failing
		tokens   Tokens
	}{
		"create":  {failing{fakeMachines: fakeMachines{}, launch: broken}, fakeTokens{}},
		"mint":    {failing{fakeMachines: fakeMachines{}}, noTokens{}},
		"deliver": {failing{fakeMachines: fakeMachines{}, deliver: broken}, fakeTokens{}},
	} {
		if _, err := New(kube, c.machines, c.tokens).Create(context.Background(), claim); err == nil || len(c.machines.fakeMachines) != 0 {
			t.Errorf("%s: err %v, left %v", name, err, c.machines.fakeMachines)
		}
	}
}

func TestANodeClaimsLife(t *testing.T) {
	ctx := context.Background()
	class := &v1alpha1.VirtaxNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.VirtaxNodeClassSpec{Point: "pnt_1", Network: "net_1"}}
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(class).Build()
	p := New(kube, fakeMachines{}, fakeTokens{})
	claim := &v1.NodeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "default-abc", Labels: map[string]string{v1.NodePoolLabelKey: "default"}},
		Spec:       v1.NodeClaimSpec{NodeClassRef: &v1.NodeClassReference{Name: "default"}},
	}

	made, err := p.Create(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	if made.Status.ProviderID != "virtax://default-abc" || made.Status.ImageID != "pnt_1" {
		t.Fatalf("status %+v", made.Status)
	}
	if cpu := made.Status.Capacity.Cpu().Value(); cpu != 2 {
		t.Fatalf("cpu %d", cpu)
	}
	if got := made.Labels["node.kubernetes.io/instance-type"]; got != "virtax-2c-2048m" {
		t.Fatalf("instance type %q", got)
	}

	if got := delivered["default-abc:/run/vxk-token"]; got != "secret-token" {
		t.Fatalf("delivered %q", got)
	}
	claim.Status = made.Status
	if d, err := p.GetDriftStatus(ctx, claim); err != nil || d != cloudprovider.NotDrifted {
		t.Fatalf("drift %v %v", d, err)
	}
	class.Spec.Point = "pnt_2"
	if err := kube.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	if d, _ := p.GetDriftStatus(ctx, claim); d.Action != cloudprovider.ReplaceNode || d.Validate() != nil {
		t.Fatalf("drift %v", d)
	}

	if err := p.Delete(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, claim); !cloudprovider.IsNodeClaimNotFoundError(err) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := p.Get(ctx, "aws:///i-1"); !cloudprovider.IsNodeClaimNotFoundError(err) {
		t.Fatalf("foreign id: %v", err)
	}
}
