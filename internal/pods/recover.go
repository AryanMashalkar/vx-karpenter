package pods

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

// Recover takes up the node's pods from what the API server says of them and from the machines there are, as after a
// restart. It is called before virtual-kubelet starts: a pod known here is not created again, so one that was Running
// and Ready stays so.
func (p *Provider) Recover(ctx context.Context, node string, pods []corev1.Pod) error {
	states, err := p.machines.States(ctx)
	if err != nil {
		return err
	}
	there, hibernated := map[string]bool{}, map[string]bool{}
	for _, s := range states {
		there[s.Name], hibernated[s.Name] = true, s.Asleep
	}
	for i := range pods {
		pod := pods[i].DeepCopy()
		if pod.Spec.NodeName != node {
			continue
		}
		name := MachineName(pod)
		var waiting *corev1.ContainerStateWaiting
		if len(pod.Status.ContainerStatuses) > 0 {
			waiting = pod.Status.ContainerStatuses[0].State.Waiting
		}
		// Without a machine, a pod that had not run, or was between two machines, is left for virtual-kubelet to
		// create. One that ran is kept: it must not be run a second time, and Sync finds its machine lost.
		restarting := waiting != nil && waiting.Reason == restartingReason
		if !finished(pod) && !there[name] && (pod.Status.Phase != corev1.PodRunning || restarting) {
			continue
		}
		k := key(pod.Namespace, pod.Name)
		p.mu.Lock()
		p.pods[k] = pod.DeepCopy()
		// Also one that has lost its annotation: Rest wakes it.
		if hibernated[name] && !finished(pod) && p.Sleeping != nil {
			p.naps[pod.UID] = asleep
		}
		// A pod that was Ready has had its turn to be captured: what it has done since is not to be copied.
		if len(pod.Status.ContainerStatuses) > 0 && pod.Status.ContainerStatuses[0].Ready {
			p.tried[pod.UID] = true
		}
		if finished(pod) && there[name] {
			p.leftover[name] = true
		}
		p.mu.Unlock()
		if !finished(pod) && there[name] {
			p.started(k, pod)
		}
	}
	return nil
}
