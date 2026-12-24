package point

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// world is a cluster, a virtax and a token store that note what is done to them, in order.
type world struct {
	kube    *fake.Clientset
	did     []string
	args    []string
	written map[string][]byte
	token   bool // whether the API server still lets the token in
	lasting bool // the token cannot be got rid of
	fail    string
}

func (w *world) note(what string) error {
	w.did = append(w.did, what)
	if what == w.fail {
		return errors.New(what + " failed")
	}
	return nil
}

func (w *world) Mint(context.Context) (string, error) {
	w.token = true
	return "K10abc::id.secret", w.note("mint")
}
func (w *world) Revoke(context.Context, string) error {
	if !w.lasting {
		w.token = false
	}
	return w.note("revoke")
}
func (w *world) Refused(context.Context, string) (bool, error) { return !w.token, nil }

func (w *world) Template(ctx context.Context, name, image, network string, shape virtax.Shape, command, args []string) (string, error) {
	w.args = args
	if err := w.note("template " + image + " " + network); err != nil {
		return "", err
	}
	// The machine's k3s joins: the node appears, Ready.
	_, err := w.kube.CoreV1().Nodes().Create(ctx, &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}, metav1.CreateOptions{})
	return "mch_1", err
}
func (w *world) Write(_ context.Context, _, path string, content []byte) error {
	w.written[path] = content
	return w.note("write " + path)
}
func (w *world) RunIn(_ context.Context, _ string, args ...string) (int, error) {
	return 0, w.note("run " + strings.Join(args, " "))
}
func (w *world) Capture(context.Context, string, string) (string, error) {
	if w.token {
		return "", errors.New("captured while the token still works")
	}
	return "pnt_1", w.note("capture")
}
func (w *world) Stop(context.Context, string) error            { return w.note("stop") }
func (w *world) DiscardTemplate(context.Context, string) error { return w.note("discard") }

func newWorld(t *testing.T) (*world, *Maker) {
	w := &world{kube: fake.NewClientset(), written: map[string][]byte{}}
	// The kubelet says which image each container has once it is pulled.
	w.kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		for _, c := range pod.Spec.Containers {
			w.did = append(w.did, "pull "+c.Image+" on "+pod.Spec.NodeName)
			pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{Name: c.Name, ImageID: "sha256:1"})
		}
		return true, pod, w.kube.Tracker().Create(action.GetResource(), pod, action.GetNamespace())
	})
	return w, &Maker{Machines: w, Tokens: w, Kube: w.kube, Poll: time.Millisecond, Log: t.Logf}
}

var config = Config{Name: "vx-point-a", NodeImage: "k3s:v1", Network: "net_1", Server: "10.0.0.2", CPUs: 2, Memory: 1 << 30, Images: []string{"busybox:1", "nginx:1"}}

func within(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestThePointIsTakenOnlyOnceItsTokenIsRefused(t *testing.T) {
	w, m := newWorld(t)
	point, err := m.Make(within(t), config)
	if err != nil || point != "pnt_1" {
		t.Fatal(point, err, w.did)
	}
	want := []string{
		"mint", "template k3s:v1 net_1", "write /vxk-node.sh", "write /vxk-go",
		"pull busybox:1 on vx-point-a", "pull nginx:1 on vx-point-a",
		"run touch /run/vxk-stop", "run test -f /run/vxk-ready", "revoke", "capture", "stop",
	}
	if !slices.Equal(w.did, want) {
		t.Fatalf("did %q", w.did)
	}
	if !slices.Equal(w.args[len(w.args)-3:], []string{"image", "10.0.0.2", "K10abc::id.secret"}) {
		t.Fatalf("the script's arguments: %q", w.args)
	}
	if !strings.Contains(string(w.written["/vxk-node.sh"]), "/run/vxk-token") {
		t.Fatal("the script written does not wait for a token")
	}
	left, err := w.kube.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
	if err != nil || len(left.Items) != 0 {
		t.Fatalf("nodes left: %v %v", left.Items, err)
	}
	pods, err := w.kube.CoreV1().Pods("default").List(context.Background(), metav1.ListOptions{})
	if err != nil || len(pods.Items) != 0 {
		t.Fatalf("pods left: %v %v", pods.Items, err)
	}
}

func TestATokenThatGoesOnWorkingIsNeverCaptured(t *testing.T) {
	w, m := newWorld(t)
	w.lasting = true
	if point, err := m.Make(within(t), config); err == nil {
		t.Fatal("point", point)
	}
	if slices.Contains(w.did, "capture") || !slices.Contains(w.did, "discard") {
		t.Fatalf("did %q", w.did)
	}
}

// Whatever fails, no token is left working, and no machine or node is left behind.
func TestAFailureLeavesNothingBehind(t *testing.T) {
	for _, step := range []string{"template k3s:v1 net_1", "write /vxk-go", "run touch /run/vxk-stop", "capture"} {
		w, m := newWorld(t)
		w.fail = step
		if _, err := m.Make(within(t), config); err == nil {
			t.Errorf("%s: no error", step)
		}
		if w.token || !slices.Contains(w.did, "discard") {
			t.Errorf("%s: token works %v, did %q", step, w.token, w.did)
		}
		if left, _ := w.kube.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{}); len(left.Items) != 0 {
			t.Errorf("%s: nodes left %v", step, left.Items)
		}
	}
}

func TestTheNodeImageFollowsTheClustersVersion(t *testing.T) {
	control := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "server", Labels: map[string]string{"node-role.kubernetes.io/control-plane": "true"}},
		Status: corev1.NodeStatus{
			NodeInfo:  corev1.NodeSystemInfo{KubeletVersion: "v1.37.4+k3s1"},
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "server"}, {Type: corev1.NodeInternalIP, Address: "10.0.0.2"}},
		},
	}
	got := Config{}
	if err := got.FromCluster(context.Background(), fake.NewClientset(control)); err != nil {
		t.Fatal(err)
	}
	if got.Server != "10.0.0.2" || got.NodeImage != "docker.io/rancher/k3s:v1.37.4-k3s1" {
		t.Fatalf("%+v", got)
	}
	said := Config{Server: "10.9.9.9", NodeImage: "mine"}
	if err := said.FromCluster(context.Background(), fake.NewClientset()); err != nil || said.Server != "10.9.9.9" || said.NodeImage != "mine" {
		t.Fatal(said, err)
	}
	control.Status.NodeInfo.KubeletVersion = "v1.37.4"
	other := Config{}
	if err := other.FromCluster(context.Background(), fake.NewClientset(control)); err == nil {
		t.Fatalf("an image %q for a cluster that is not k3s", other.NodeImage)
	}
}

// Cleaning up after a failure removes the node of the template's name, so that name must be nobody's.
func TestANodesNameIsNotTakenForATemplate(t *testing.T) {
	w, m := newWorld(t)
	worker := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: config.Name}}
	if err := w.kube.Tracker().Add(worker); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Make(within(t), config); err == nil || len(w.did) != 0 {
		t.Fatalf("err %v, did %q", err, w.did)
	}
	if _, err := w.kube.CoreV1().Nodes().Get(context.Background(), config.Name, metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
}

// The point is every node's memory and disk: nothing that ran on the template by the way may be in it.
func TestTheTemplateTakesNoWorkAndKeepsNoPodsData(t *testing.T) {
	script := string(Script)
	_, template, ok := strings.Cut(script, "\ntemplate | image)\n")
	if !ok {
		t.Fatal("no template mode")
	}
	priming, after, ok := strings.Cut(template, "# 2.")
	if !ok || !strings.Contains(priming, "--node-taint="+TemplateTaint+":NoSchedule") {
		t.Fatalf("the template joins untainted:\n%s", priming)
	}
	before, restored, ok := strings.Cut(after, "# 4.")
	if !ok || strings.Contains(restored, TemplateTaint) {
		t.Fatal("a restored node keeps the template's taint")
	}
	if !strings.Contains(priming, "k3s crictl rmp -f -a") {
		t.Error("pods' containers, and what they wrote, stay in containerd")
	}
	for _, dir := range []string{"/var/lib/kubelet/pods", "/var/log/pods", "/var/log/containers", "/var/lib/rancher/k3s/storage"} {
		if !strings.Contains(before, dir) {
			t.Errorf("%s is captured", dir)
		}
	}
	// A volume that could not be unmounted must not be emptied through its mount.
	if !strings.Contains(before, "grep -q ' /var/lib/kubelet/' /proc/mounts && exit 1") {
		t.Error("data is removed with volumes still mounted")
	}
}
