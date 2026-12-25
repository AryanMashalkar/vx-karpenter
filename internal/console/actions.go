package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Exec runs a command in a pod, writes what it prints to out and gives its exit code.
type Exec func(ctx context.Context, namespace, pod string, command []string, out io.Writer) (int, error)

const (
	managedBy = "app.kubernetes.io/managed-by"
	manager   = "vx-console"
	mostShown = 64 << 10
)

// What a pod machine made here runs: it says that it is up and then keeps saying the time.
var machineCommand = []string{"sh", "-c", "echo a virtax machine is up; uname -r; while true; do date -u; sleep 5; done"}

// action is told to the stream once something was done, so that the page and a recording show it.
type action struct {
	At      int64  `json:"at"`
	Kind    string `json:"kind"` // scale, machine, delete, logs or exec
	Pod     string `json:"pod,omitempty"`
	Command string `json:"command,omitempty"`
	Output  string `json:"output,omitempty"`
	Code    int    `json:"code"`
	Millis  int64  `json:"ms"`
	To      int32  `json:"replicas,omitempty"`
}

func (s *Server) done(w http.ResponseWriter, started time.Time, a action) {
	a.At, a.Millis = time.Now().UnixMilli(), time.Since(started).Milliseconds()
	data, err := json.Marshal(a)
	if err != nil {
		refuse(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.mu.Lock()
	s.hub.send(message{"action", data})
	s.hub.mu.Unlock()
	reply(w, http.StatusOK, a)
}

// failed answers with what the cluster said.
func failed(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case apierrors.IsNotFound(err):
		status = http.StatusNotFound
	case apierrors.IsForbidden(err):
		status = http.StatusForbidden
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		status = http.StatusConflict
	}
	refuse(w, status, err.Error())
}

func read(w http.ResponseWriter, r *http.Request, into any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		refuse(w, http.StatusBadRequest, "the request is not understood: "+err.Error())
		return false
	}
	return true
}

func podName(w http.ResponseWriter, name string) bool {
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		refuse(w, http.StatusBadRequest, "not a pod's name")
		return false
	}
	return true
}

func (s *Server) scale(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Replicas *int32 `json:"replicas"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Replicas == nil || *in.Replicas < 0 || *in.Replicas > s.Options.MaxReplicas {
		refuse(w, http.StatusBadRequest, "replicas is out of range")
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	deployments := s.Client.AppsV1().Deployments(s.Options.Namespace)
	scale, err := deployments.GetScale(ctx, s.Options.Deployment, metav1.GetOptions{})
	if err != nil {
		failed(w, err)
		return
	}
	scale.Spec.Replicas = *in.Replicas
	if _, err := deployments.UpdateScale(ctx, s.Options.Deployment, scale, metav1.UpdateOptions{}); err != nil {
		failed(w, err)
		return
	}
	s.done(w, started, action{Kind: "scale", To: *in.Replicas})
}

func (s *Server) machine(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Image string `json:"image"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Image == "" && len(s.Images) > 0 {
		in.Image = s.Images[0]
	}
	if !slices.Contains(s.Images, in.Image) {
		refuse(w, http.StatusBadRequest, "vx-console was not started with that image")
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	// One at a time, or two requests would both find room.
	s.creating.Lock()
	defer s.creating.Unlock()
	pods := s.Client.CoreV1().Pods(s.Options.Namespace)
	made, err := pods.List(ctx, metav1.ListOptions{LabelSelector: managedBy + "=" + manager})
	if err != nil {
		failed(w, err)
		return
	}
	if len(made.Items) >= s.MaxVMs {
		refuse(w, http.StatusConflict, "there are as many machines from here as are allowed: delete one first")
		return
	}
	suffix := make([]byte, 3)
	rand.Read(suffix)
	name := "vm-" + hex.EncodeToString(suffix)
	no, grace := false, int64(2)
	_, err = pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{managedBy: manager}},
		Spec: corev1.PodSpec{
			NodeName:                      s.Options.VirtualNode,
			Tolerations:                   []corev1.Toleration{{Key: "virtual-kubelet.io/provider", Operator: corev1.TolerationOpExists}},
			AutomountServiceAccountToken:  &no,
			EnableServiceLinks:            &no,
			TerminationGracePeriodSeconds: &grace,
			Containers:                    []corev1.Container{{Name: "machine", Image: in.Image, Command: machineCommand}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		failed(w, err)
		return
	}
	s.done(w, started, action{Kind: "machine", Pod: s.Options.Namespace + "/" + name})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Pod string `json:"pod"`
	}
	if !read(w, r, &in) || !podName(w, in.Pod) {
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	if err := s.Client.CoreV1().Pods(s.Options.Namespace).Delete(ctx, in.Pod, metav1.DeleteOptions{}); err != nil {
		failed(w, err)
		return
	}
	s.done(w, started, action{Kind: "delete", Pod: s.Options.Namespace + "/" + in.Pod})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("pod")
	if !podName(w, name) {
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	tail := int64(200)
	stream, err := s.Client.CoreV1().Pods(s.Options.Namespace).GetLogs(name, &corev1.PodLogOptions{TailLines: &tail}).Stream(ctx)
	if err != nil {
		failed(w, err)
		return
	}
	defer stream.Close()
	out := &capped{}
	if _, err := io.Copy(out, stream); err != nil {
		failed(w, err)
		return
	}
	s.done(w, started, action{Kind: "logs", Pod: s.Options.Namespace + "/" + name, Output: out.String()})
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Pod     string `json:"pod"`
		Command string `json:"command"`
	}
	if !read(w, r, &in) || !podName(w, in.Pod) {
		return
	}
	if strings.TrimSpace(in.Command) == "" || len(in.Command) > 1000 {
		refuse(w, http.StatusBadRequest, "give a command of at most 1000 characters")
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	out := &capped{}
	code, err := s.Exec(ctx, s.Options.Namespace, in.Pod, []string{"sh", "-c", in.Command}, out)
	output := out.String()
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		// What it printed until then is what there is to see; 124 is what timeout(1) exits with.
		code, output = 124, output+"\n… the command did not end in time\n"
	case err != nil:
		failed(w, err)
		return
	}
	s.done(w, started, action{Kind: "exec", Pod: s.Options.Namespace + "/" + in.Pod, Command: in.Command, Output: output, Code: code})
}

// capped keeps the newest part of what is written to it. It takes writes of stdout and stderr at once.
type capped struct {
	mu  sync.Mutex
	b   []byte
	cut bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.b = append(c.b, p...)
	if over := len(c.b) - mostShown; over > 0 {
		c.cut = true
		c.b = c.b[:copy(c.b, c.b[over:])]
	}
	return len(p), nil
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cut {
		return "… (earlier output cut)\n" + string(c.b)
	}
	return string(c.b)
}
