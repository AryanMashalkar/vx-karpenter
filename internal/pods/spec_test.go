package pods

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// tokenVolume is the volume Kubernetes gives every pod that does not turn it off.
func tokenVolume() corev1.Volume {
	return corev1.Volume{Name: "kube-api-access-x7k2p", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(420)),
		Sources: []corev1.VolumeProjection{
			{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{ExpirationSeconds: new(int64(3607)), Path: "token"}},
			{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
				Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
			{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "namespace",
				FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}}}}},
		}}}}
}

// An ordinary pod of a Deployment, as a default cluster hands it over.
func TestAPodWithWhatTheClusterAddsByDefaultIsRun(t *testing.T) {
	p, f, _ := setup(t)
	q := pod()
	q.Spec.Volumes = []corev1.Volume{tokenVolume()}
	q.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: q.Spec.Volumes[0].Name, ReadOnly: true,
		MountPath: "/var/run/secrets/kubernetes.io/serviceaccount"}}
	q.Spec.SecurityContext = &corev1.PodSecurityContext{}
	q.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{}
	q.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{}
	q.Spec.TerminationGracePeriodSeconds = new(int64(30))
	p.CreatePod(context.Background(), q)
	if len(f.ran) != 1 || len(f.ran[0].Disks) != 0 {
		t.Fatalf("ran %+v", f.ran)
	}
}

func refused(t *testing.T, what string, change func(*corev1.Pod)) {
	t.Helper()
	p, f, told := setup(t)
	q := pod()
	change(q)
	p.CreatePod(context.Background(), q)
	got := told()
	if len(f.ran) != 0 || got == nil || got.Status.Reason != "Unsupported" || got.Status.Message == "" {
		t.Errorf("%s: ran %d, told %+v", what, len(f.ran), got)
	}
}

func TestOtherProjectedVolumesAreRefused(t *testing.T) {
	with := func(name string, s corev1.VolumeProjection) func(*corev1.Pod) {
		return func(q *corev1.Pod) {
			v := tokenVolume()
			v.Name = name
			v.Projected.Sources = append(v.Projected.Sources, s)
			q.Spec.Volumes = []corev1.Volume{v}
		}
	}
	secret := corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}}}
	config := corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "c"}}}
	audience := corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "sts", Path: "token"}}
	labels := corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "l",
		FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels"}}}}}
	refused(t, "secret", with("mine", secret))
	refused(t, "secret under the token's name", with("kube-api-access-x7k2p", secret))
	refused(t, "configmap", with("kube-api-access-x7k2p", config))
	refused(t, "a token for someone else", with("kube-api-access-x7k2p", audience))
	refused(t, "labels", with("kube-api-access-x7k2p", labels))
	// A projection that is not the one the cluster adds, even of the same things.
	refused(t, "the user's own", with("mine", corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}))
}

func TestWhatASecurityContextOrHookAsksForIsNotSilentlyDropped(t *testing.T) {
	ofPod := func(c corev1.PodSecurityContext) func(*corev1.Pod) {
		return func(q *corev1.Pod) { q.Spec.SecurityContext = &c }
	}
	of := func(c corev1.SecurityContext) func(*corev1.Pod) {
		return func(q *corev1.Pod) { q.Spec.Containers[0].SecurityContext = &c }
	}
	refused(t, "pod runAsUser", ofPod(corev1.PodSecurityContext{RunAsUser: new(int64(1000))}))
	refused(t, "pod runAsGroup", ofPod(corev1.PodSecurityContext{RunAsGroup: new(int64(1000))}))
	refused(t, "pod runAsNonRoot", ofPod(corev1.PodSecurityContext{RunAsNonRoot: new(true)}))
	refused(t, "fsGroup", ofPod(corev1.PodSecurityContext{FSGroup: new(int64(2000))}))
	refused(t, "groups", ofPod(corev1.PodSecurityContext{SupplementalGroups: []int64{5}}))
	refused(t, "sysctls", ofPod(corev1.PodSecurityContext{Sysctls: []corev1.Sysctl{{Name: "a", Value: "1"}}}))
	refused(t, "seccomp profile", ofPod(corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeLocalhost}}))
	refused(t, "runAsUser", of(corev1.SecurityContext{RunAsUser: new(int64(0))}))
	refused(t, "runAsGroup", of(corev1.SecurityContext{RunAsGroup: new(int64(1))}))
	refused(t, "runAsNonRoot", of(corev1.SecurityContext{RunAsNonRoot: new(true)}))
	refused(t, "readOnlyRootFilesystem", of(corev1.SecurityContext{ReadOnlyRootFilesystem: new(true)}))
	refused(t, "privileged", of(corev1.SecurityContext{Privileged: new(true)}))
	refused(t, "no escalation", of(corev1.SecurityContext{AllowPrivilegeEscalation: new(false)}))
	refused(t, "drop", of(corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}}))
	refused(t, "add", of(corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN"}}}))
	refused(t, "postStart", func(q *corev1.Pod) {
		q.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{PostStart: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{}}}
	})
	refused(t, "preStop", func(q *corev1.Pod) {
		q.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: 1}}}
	})
	refused(t, "stopSignal", func(q *corev1.Pod) {
		q.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{StopSignal: new(corev1.SIGINT)}
	})
}

func TestVariablesInCommandAndArgsAreExpandedAsKubernetesDoes(t *testing.T) {
	p, f, _ := setup(t)
	q := pod()
	q.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "A", Value: "one"}, {Name: "EMPTY"}, {Name: "B", Value: "$(A)"}}
	q.Spec.Containers[0].Command = []string{"/bin/$(A)", "$(A)-$(A)$(EMPTY)"}
	q.Spec.Containers[0].Args = []string{"$$(A)", "$$$(A)", "$(NOPE)", "$(A", "$A", "a$", "$$", "$(B)"}
	p.CreatePod(context.Background(), q)
	// B's own value is as given: virtual-kubelet has expanded the environment before the pod gets here.
	if w := f.ran[0]; !slices.Equal(w.Command, []string{"/bin/one", "one-one"}) ||
		!slices.Equal(w.Args, []string{"$(A)", "$one", "$(NOPE)", "$(A", "$A", "a$", "$", "$(A)"}) {
		t.Fatalf("%q %q", w.Command, w.Args)
	}
	if q.Spec.Containers[0].Command[0] != "/bin/$(A)" {
		t.Fatal("the pod was changed")
	}
}

func TestADeletedPodsMachineHasThePodsGraceToStop(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		spec, deletion *int64
		want           time.Duration
	}{
		{nil, nil, 30 * time.Second},
		{new(int64(90)), nil, 90 * time.Second},
		{new(int64(90)), new(int64(5)), 5 * time.Second},
		// Never none at all: its volumes may hold what is not yet written.
		{new(int64(90)), new(int64(0)), time.Second},
	} {
		p, f, _ := setup(t)
		q := pod()
		q.Spec.TerminationGracePeriodSeconds = c.spec
		p.CreatePod(ctx, q)
		going := q.DeepCopy()
		going.DeletionTimestamp, going.DeletionGracePeriodSeconds = new(metav1.Now()), c.deletion
		if err := p.DeletePod(ctx, going); err != nil {
			t.Fatal(err)
		}
		if len(f.graces) != 1 || f.graces[0] != c.want {
			t.Errorf("%v: %v", c.want, f.graces)
		}
	}
}
