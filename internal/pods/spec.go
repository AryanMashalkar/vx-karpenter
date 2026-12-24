package pods

import (
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// defaultToken says the volume is the one Kubernetes adds to a pod for its service account: the token for the API
// server, the cluster's CA and the namespace. A pod machine does not get it. Anything else projected, which a pod's
// author asked for, is not to be left out in silence.
func defaultToken(v corev1.Volume) bool {
	if v.Projected == nil || !strings.HasPrefix(v.Name, "kube-api-access-") {
		return false
	}
	for _, s := range v.Projected.Sources {
		switch {
		case s.Secret != nil || s.ClusterTrustBundle != nil || s.PodCertificate != nil:
			return false
		case s.ServiceAccountToken != nil:
			if s.ServiceAccountToken.Audience != "" || s.ServiceAccountToken.Path != "token" {
				return false
			}
		case s.ConfigMap != nil:
			if s.ConfigMap.Name != "kube-root-ca.crt" {
				return false
			}
		case s.DownwardAPI != nil:
			for _, item := range s.DownwardAPI.Items {
				if item.FieldRef == nil || item.FieldRef.FieldPath != "metadata.namespace" {
					return false
				}
			}
		default: // a kind of source not known here
			return false
		}
	}
	return true
}

// badSecurity says what of the pod's securityContext and lifecycle would change how it runs if ignored, or nothing.
// A seccomp or AppArmor profile that only keeps to the runtime's default is let by: it guards a kernel that is shared,
// and a pod machine has its own.
func badSecurity(pod *corev1.Pod) string {
	var asked []string
	ask := func(yes bool, field string) {
		if yes {
			asked = append(asked, field)
		}
	}
	local := func(s *corev1.SeccompProfile, a *corev1.AppArmorProfile) {
		ask(s != nil && s.Type == corev1.SeccompProfileTypeLocalhost, "seccompProfile")
		ask(a != nil && a.Type == corev1.AppArmorProfileTypeLocalhost, "appArmorProfile")
	}
	if s := pod.Spec.SecurityContext; s != nil {
		ask(s.RunAsUser != nil, "runAsUser")
		ask(s.RunAsGroup != nil, "runAsGroup")
		ask(s.RunAsNonRoot != nil && *s.RunAsNonRoot, "runAsNonRoot")
		ask(s.FSGroup != nil, "fsGroup")
		ask(len(s.SupplementalGroups) > 0, "supplementalGroups")
		ask(s.SupplementalGroupsPolicy != nil && *s.SupplementalGroupsPolicy != corev1.SupplementalGroupsPolicyMerge, "supplementalGroupsPolicy")
		ask(len(s.Sysctls) > 0, "sysctls")
		ask(s.SELinuxOptions != nil && *s.SELinuxOptions != (corev1.SELinuxOptions{}), "seLinuxOptions")
		local(s.SeccompProfile, s.AppArmorProfile)
	}
	c := pod.Spec.Containers[0]
	if s := c.SecurityContext; s != nil {
		ask(s.RunAsUser != nil, "runAsUser")
		ask(s.RunAsGroup != nil, "runAsGroup")
		ask(s.RunAsNonRoot != nil && *s.RunAsNonRoot, "runAsNonRoot")
		ask(s.ReadOnlyRootFilesystem != nil && *s.ReadOnlyRootFilesystem, "readOnlyRootFilesystem")
		ask(s.Privileged != nil && *s.Privileged, "privileged")
		ask(s.AllowPrivilegeEscalation != nil && !*s.AllowPrivilegeEscalation, "allowPrivilegeEscalation: false")
		ask(s.Capabilities != nil && len(s.Capabilities.Add)+len(s.Capabilities.Drop) > 0, "capabilities")
		ask(s.ProcMount != nil && *s.ProcMount != corev1.DefaultProcMount, "procMount")
		ask(s.SELinuxOptions != nil && *s.SELinuxOptions != (corev1.SELinuxOptions{}), "seLinuxOptions")
		local(s.SeccompProfile, s.AppArmorProfile)
	}
	if len(asked) > 0 {
		return "securityContext: not supported, and not to be ignored: " + strings.Join(asked, ", ")
	}
	if l := c.Lifecycle; l != nil && (l.PostStart != nil || l.PreStop != nil || l.StopSignal != nil) {
		return "lifecycle: postStart, preStop and stopSignal are not supported"
	}
	return ""
}

// expand replaces each $(NAME) of a command or argument with that variable of the container's environment, as a
// kubelet does: $$ stands for $, and what names no variable stays as written.
func expand(s string, vars map[string]string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 == len(s) {
			out.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case '$':
			out.WriteByte('$')
			i++
		case '(':
			end := strings.IndexByte(s[i+2:], ')')
			if end < 0 {
				out.WriteString("$(")
				i++
				continue
			}
			end += i + 2
			if v, ok := vars[s[i+2:end]]; ok {
				out.WriteString(v)
			} else {
				out.WriteString(s[i : end+1])
			}
			i = end
		default:
			out.WriteByte('$')
		}
	}
	return out.String()
}

func expandAll(all []string, vars map[string]string) []string {
	var out []string
	for _, s := range all {
		out = append(out, expand(s, vars))
	}
	return out
}

// graceOf is how long the pod's program has to end once asked to. It is never no time at all: the machine's volumes
// may hold what is not yet written.
func graceOf(pod *corev1.Pod) time.Duration {
	seconds := int64(corev1.DefaultTerminationGracePeriodSeconds)
	if s := pod.Spec.TerminationGracePeriodSeconds; s != nil {
		seconds = *s
	}
	if s := pod.DeletionGracePeriodSeconds; s != nil {
		seconds = *s
	}
	return time.Duration(max(1, seconds)) * time.Second
}
