package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

type fixture struct {
	t      *testing.T
	client *fake.Clientset
	server *Server
	http   *httptest.Server
	ran    []string
	scaled []int32
}

const token = "test-token"

func newFixture(t *testing.T) *fixture {
	replicas := int32(0)
	f := &fixture{t: t, client: fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "vx-demo", Name: "work"}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "vx-demo", Name: "a"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "dns"}},
	)}
	f.client.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Namespace: "vx-demo", Name: "work"}}, nil
	})
	f.client.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		s := a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
		f.scaled = append(f.scaled, s.Spec.Replicas)
		return true, s, nil
	})
	f.server = &Server{
		Token: token, Options: options(), Hosts: []string{"127.0.0.1", "localhost"},
		Client:  f.client,
		Images:  []string{"docker.io/library/busybox:1.37"},
		MaxVMs:  2,
		Timeout: 5 * time.Second,
		Exec: func(_ context.Context, ns, pod string, command []string, out io.Writer) (int, error) {
			f.ran = append(f.ran, ns+"/"+pod+": "+strings.Join(command, " "))
			if command[len(command)-1] == "boom" {
				return 0, errors.New("no such machine")
			}
			io.WriteString(out, "hello\n")
			return 7, nil
		},
		Web: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>page")}},
	}
	f.http = httptest.NewServer(f.server.Handler())
	t.Cleanup(f.http.Close)
	return f
}

type request struct {
	method, path, body string
	header             map[string]string
	host               string
}

func (f *fixture) do(r request) (int, string) {
	f.t.Helper()
	req, err := http.NewRequest(r.method, f.http.URL+r.path, strings.NewReader(r.body))
	if err != nil {
		f.t.Fatal(err)
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	if r.host != "" {
		req.Host = r.host
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// authed is a request as the page makes it.
func (f *fixture) authed(method, path, body string) (int, string) {
	return f.do(request{method: method, path: path, body: body, header: map[string]string{
		"X-VX-Token": token, "Origin": f.http.URL, "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}})
}

func TestAuth(t *testing.T) {
	f := newFixture(t)
	good := func() map[string]string {
		return map[string]string{"X-VX-Token": token, "Origin": f.http.URL, "Content-Type": "application/json"}
	}
	for name, c := range map[string]struct {
		change func(map[string]string)
		host   string
		want   int
	}{
		"no token":       {change: func(h map[string]string) { delete(h, "X-VX-Token") }, want: 401},
		"wrong token":    {change: func(h map[string]string) { h["X-VX-Token"] = "test-tokem" }, want: 401},
		"other origin":   {change: func(h map[string]string) { h["Origin"] = "http://evil.example" }, want: 403},
		"null origin":    {change: func(h map[string]string) { h["Origin"] = "null" }, want: 403},
		"cross site":     {change: func(h map[string]string) { h["Sec-Fetch-Site"] = "cross-site" }, want: 403},
		"not json":       {change: func(h map[string]string) { h["Content-Type"] = "text/plain" }, want: 415},
		"rebound name":   {change: func(map[string]string) {}, host: "evil.example:8484", want: 403},
		"as the page":    {change: func(map[string]string) {}, want: 200},
		"without origin": {change: func(h map[string]string) { delete(h, "Origin") }, want: 200},
	} {
		h := good()
		c.change(h)
		if got, body := f.do(request{method: "POST", path: "/api/scale", body: `{"replicas":1}`, header: h, host: c.host}); got != c.want {
			t.Errorf("%s: %d %s, want %d", name, got, body, c.want)
		}
	}
	if len(f.scaled) != 2 {
		t.Errorf("only the two allowed requests did anything: %v", f.scaled)
	}
	for _, path := range []string{"/api/stream", "/api/logs?pod=a"} {
		if got, _ := f.do(request{method: "GET", path: path}); got != 401 {
			t.Errorf("%s without a token: %d", path, got)
		}
	}
	if got, body := f.do(request{method: "GET", path: "/"}); got != 200 || !contains(body, "page") {
		t.Errorf("the page needs no token: %d %s", got, body)
	}
	if got, _ := f.do(request{method: "GET", path: "/", host: "evil.example"}); got != 403 {
		t.Errorf("a name that is not ours is refused: %d", got)
	}
}

func TestScale(t *testing.T) {
	f := newFixture(t)
	for body, want := range map[string]int{`{"replicas":3}`: 200, `{"replicas":0}`: 200, `{"replicas":5}`: 400, `{"replicas":-1}`: 400, `nonsense`: 400, `{}`: 400} {
		if got, out := f.authed("POST", "/api/scale", body); got != want {
			t.Errorf("%s: %d %s, want %d", body, got, out, want)
		}
	}
}

func TestMachines(t *testing.T) {
	f := newFixture(t)
	if got, out := f.authed("POST", "/api/machines", `{"image":"evil/miner"}`); got != 400 {
		t.Errorf("only the images given at start: %d %s", got, out)
	}
	for _, want := range []int{200, 200, 409} {
		if got, out := f.authed("POST", "/api/machines", `{}`); got != want {
			t.Fatalf("%d %s, want %d", got, out, want)
		}
	}
	pods, _ := f.client.CoreV1().Pods("vx-demo").List(t.Context(), metav1.ListOptions{LabelSelector: managedBy + "=" + manager})
	if len(pods.Items) != 2 {
		t.Fatalf("%d pods", len(pods.Items))
	}
	p := pods.Items[0]
	if p.Spec.NodeName != "virtax" || p.Spec.Containers[0].Image != "docker.io/library/busybox:1.37" ||
		len(p.Spec.Tolerations) != 1 || p.Spec.Tolerations[0].Key != "virtual-kubelet.io/provider" {
		t.Errorf("pod: %+v", p.Spec)
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t)
	for body, want := range map[string]int{`{"pod":"a"}`: 200, `{"pod":"dns"}`: 404, `{"pod":""}`: 400, `{"pod":"../x"}`: 400} {
		if got, out := f.authed("POST", "/api/delete", body); got != want {
			t.Errorf("%s: %d %s, want %d", body, got, out, want)
		}
	}
	if _, err := f.client.CoreV1().Pods("kube-system").Get(t.Context(), "dns", metav1.GetOptions{}); err != nil {
		t.Error("a pod outside the demo namespace was touched")
	}
}

func TestExecAndLogs(t *testing.T) {
	f := newFixture(t)
	messages, stop := f.server.hub.subscribe()
	defer stop()
	got, out := f.authed("POST", "/api/exec", `{"pod":"a","command":"echo hello"}`)
	if got != 200 || !contains(out, `"output":"hello\n"`) || !contains(out, `"code":7`) {
		t.Fatalf("%d %s", got, out)
	}
	if len(f.ran) != 1 || f.ran[0] != "vx-demo/a: sh -c echo hello" {
		t.Errorf("ran %v", f.ran)
	}
	// What was done is told to the stream, so that a recording has it.
	select {
	case m := <-messages:
		if m.event != "action" || !contains(string(m.data), "echo hello") {
			t.Errorf("%s %s", m.event, m.data)
		}
	case <-time.After(time.Second):
		t.Error("nothing was told")
	}
	if got, out := f.authed("POST", "/api/exec", `{"pod":"a","command":"boom"}`); got != 502 || !contains(out, "no such machine") {
		t.Errorf("%d %s", got, out)
	}
	if got, _ := f.authed("POST", "/api/exec", `{"pod":"a","command":""}`); got != 400 {
		t.Error("an empty command")
	}
	got, out = f.authed("GET", "/api/logs?pod=a", "")
	if got != 200 || !contains(out, "fake logs") {
		t.Errorf("logs: %d %s", got, out)
	}
}

func TestStream(t *testing.T) {
	f := newFixture(t)
	f.server.Publish(State{Cluster: Cluster{Namespace: "vx-demo"}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", f.http.URL+"/api/stream", nil)
	req.Header.Set("X-VX-Token", token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	next := func() (string, string) {
		event := ""
		for lines.Scan() {
			if e, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				event = e
			}
			if d, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return event, d
			}
		}
		t.Fatal("the stream ended")
		return "", ""
	}
	// A new listener is given the state there is.
	if e, d := next(); e != "state" || !contains(d, "vx-demo") {
		t.Fatalf("%s %s", e, d)
	}
	f.server.Publish(State{Cluster: Cluster{Namespace: "vx-demo"}}) // the same: not told again
	f.server.Publish(State{Cluster: Cluster{Namespace: "vx-demo", Replicas: 2}})
	if _, d := next(); !contains(d, `"replicas":2`) {
		t.Errorf("only changes are told: %s", d)
	}
}
