// Package point makes the point that nodes are restored from: a node that has joined once, has its images, has
// forgotten who it was and holds no token that still works.
package point

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// Script is what the template machine runs, and so what every node restored from its point goes on running.
//
//go:embed node.sh
var Script []byte

// TemplateTaint keeps other work off the template node while it is joined. node.sh gives it; restored nodes join
// without it. The pod that pulls the images tolerates it.
const TemplateTaint = "karpenter.vx-karpenter.dev/template"

// The machine waits for the script to be written, then runs it.
const boot = `while [ ! -f /vxk-go ]; do sleep 0.1; done; /bin/sh /vxk-node.sh "$@"; echo "node.sh ended with $?"; sleep 3600`

// Machines is what making a point needs of virtax.
type Machines interface {
	Template(ctx context.Context, name, image, network string, shape virtax.Shape, command, args []string) (string, error)
	Write(ctx context.Context, id, path string, content []byte) error
	RunIn(ctx context.Context, id string, args ...string) (int, error)
	Capture(ctx context.Context, id, name string) (string, error)
	Stop(ctx context.Context, id string) error
	DiscardTemplate(ctx context.Context, name string) error
}

// Tokens makes the join token the template joins with, and takes it away again.
type Tokens interface {
	Mint(ctx context.Context) (string, error)
	Revoke(ctx context.Context, token string) error
	Refused(ctx context.Context, token string) (bool, error)
}

// Config says what point to make.
type Config struct {
	Name      string // of the template machine, its node and the point
	NodeImage string // the k3s image, of the cluster's version
	Network   string
	Server    string // the k3s server's address on the network
	CPUs      uint32
	Memory    uint64   // bytes
	Images    []string // pulled before the point is taken, so that nodes have them
}

var k3sVersion = regexp.MustCompile(`^(v\d+\.\d+\.\d+)\+(k3s\d+)$`)

// FromCluster fills in the server's address and the node image from the cluster's control-plane node, where not said.
func (c *Config) FromCluster(ctx context.Context, kube kubernetes.Interface) error {
	if c.Server != "" && c.NodeImage != "" {
		return nil
	}
	nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/control-plane"})
	if err != nil {
		return fmt.Errorf("finding the server: %w", err)
	}
	if len(nodes.Items) == 0 {
		return errors.New("no control-plane node: say --server and --node-image")
	}
	server := nodes.Items[0]
	for _, a := range server.Status.Addresses {
		if c.Server == "" && a.Type == corev1.NodeInternalIP {
			c.Server = a.Address
		}
	}
	if c.Server == "" {
		return fmt.Errorf("node %s has no internal address: say --server", server.Name)
	}
	if c.NodeImage == "" {
		v := k3sVersion.FindStringSubmatch(server.Status.NodeInfo.KubeletVersion)
		if v == nil {
			return fmt.Errorf("node %s runs %s, which is not k3s: only k3s nodes can be made", server.Name, server.Status.NodeInfo.KubeletVersion)
		}
		c.NodeImage = "docker.io/rancher/k3s:" + v[1] + "-" + v[2]
	}
	return nil
}

// Maker makes points.
type Maker struct {
	Machines Machines
	Tokens   Tokens
	Kube     kubernetes.Interface
	Log      func(format string, args ...any)
	Poll     time.Duration
}

// Make returns the id of a new point. The template machine is left stopped. ctx bounds the whole of it.
func (m *Maker) Make(ctx context.Context, c Config) (point string, err error) {
	switch _, err := m.Kube.CoreV1().Nodes().Get(ctx, c.Name, metav1.GetOptions{}); {
	case err == nil:
		return "", fmt.Errorf("there is a node %s already: choose another name", c.Name)
	case !apierrors.IsNotFound(err):
		return "", err
	}
	token, err := m.Tokens.Mint(ctx)
	if err != nil {
		return "", fmt.Errorf("making a join token: %w", err)
	}
	made := false
	// Also runs when ctx is what failed.
	defer func() {
		if err == nil {
			return
		}
		tidy, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if e := m.Tokens.Revoke(tidy, token); e != nil {
			err = errors.Join(err, fmt.Errorf("the join token may still work, remove its secret in kube-system: %w", e))
		}
		if !made {
			return
		}
		if e := m.Machines.DiscardTemplate(tidy, c.Name); e != nil {
			err = errors.Join(err, fmt.Errorf("machine %s may be left: %w", c.Name, e))
		}
		if e := m.deleteNode(tidy, c.Name); e != nil {
			err = errors.Join(err, e)
		}
	}()

	m.Log("making machine %s from %s", c.Name, c.NodeImage)
	made = true // a part may be made even when the whole fails
	id, err := m.Machines.Template(ctx, c.Name, c.NodeImage, c.Network, virtax.Shape{CPUs: c.CPUs, Memory: c.Memory},
		[]string{"/bin/sh", "-c"}, []string{boot, "vxk", "image", c.Server, token})
	if err != nil {
		return "", err
	}
	if err := m.Machines.Write(ctx, id, "/vxk-node.sh", Script); err != nil {
		return "", fmt.Errorf("writing the script: %w", err)
	}
	if err := m.Machines.Write(ctx, id, "/vxk-go", nil); err != nil {
		return "", fmt.Errorf("starting the script: %w", err)
	}
	m.Log("waiting for the node to join and be Ready")
	if err := m.until(ctx, "the node to be Ready", func() (bool, error) { return m.ready(ctx, c.Name) }); err != nil {
		return "", err
	}
	if err := m.pull(ctx, c.Name, c.Images); err != nil {
		return "", err
	}
	m.Log("stopping k3s and forgetting who the node was")
	if code, err := m.Machines.RunIn(ctx, id, "touch", "/run/vxk-stop"); err != nil || code != 0 {
		return "", fmt.Errorf("stopping k3s: exit code %d: %w", code, err)
	}
	if err := m.until(ctx, "the node to forget itself", func() (bool, error) {
		code, err := m.Machines.RunIn(ctx, id, "test", "-f", "/run/vxk-ready")
		return code == 0, err
	}); err != nil {
		return "", err
	}
	if err := m.deleteNode(ctx, c.Name); err != nil {
		return "", err
	}
	// The machine's memory still holds the token, so it must be useless before anything is captured.
	if err := m.Tokens.Revoke(ctx, token); err != nil {
		return "", fmt.Errorf("revoking the join token: %w", err)
	}
	if err := m.until(ctx, "the revoked token to be refused", func() (bool, error) { return m.Tokens.Refused(ctx, token) }); err != nil {
		return "", err
	}
	m.Log("the token the machine joined with is refused; capturing")
	if point, err = m.Machines.Capture(ctx, id, c.Name); err != nil {
		return "", err
	}
	if err := m.Machines.Stop(ctx, id); err != nil {
		m.Log("machine %s could not be stopped: %v", c.Name, err)
	}
	return point, nil
}

func (m *Maker) until(ctx context.Context, what string, done func() (bool, error)) error {
	var last error
	for {
		ok, err := done()
		if ok && err == nil {
			return nil
		}
		if err != nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, errors.Join(ctx.Err(), last))
		case <-time.After(m.Poll):
		}
	}
}

func (m *Maker) ready(ctx context.Context, name string) (bool, error) {
	node, err := m.Kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue, nil
		}
	}
	return false, nil
}

func (m *Maker) deleteNode(ctx context.Context, name string) error {
	if err := m.Kube.CoreV1().Nodes().Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting node %s: %w", name, err)
	}
	return nil
}

// pull runs a pod of the images on the node, only so that the node has them: whether they go on running is nothing.
func (m *Maker) pull(ctx context.Context, node string, images []string) error {
	if len(images) == 0 {
		return nil
	}
	pods := m.Kube.CoreV1().Pods("default")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: node},
		Spec: corev1.PodSpec{
			NodeName: node, RestartPolicy: corev1.RestartPolicyNever,
			Tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
		},
	}
	for i, image := range images {
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: fmt.Sprintf("image-%d", i), Image: image})
	}
	m.Log("pulling %v", images)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("creating the pod that pulls the images: %w", err)
	}
	remove := func(ctx context.Context) error {
		soon := int64(1)
		err := pods.Delete(ctx, node, metav1.DeleteOptions{GracePeriodSeconds: &soon})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	err := m.until(ctx, "the images to be pulled", func() (bool, error) {
		now, err := pods.Get(ctx, node, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		pulled := 0
		for _, s := range now.Status.ContainerStatuses {
			if s.ImageID != "" {
				pulled++
			}
		}
		return pulled == len(images), nil
	})
	if err != nil {
		tidy, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return errors.Join(err, remove(tidy))
	}
	if err := remove(ctx); err != nil {
		return err
	}
	// Its containers must be gone before the machine's memory is kept.
	return m.until(ctx, "the pod to be gone", func() (bool, error) {
		_, err := pods.Get(ctx, node, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
}
