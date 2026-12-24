// Package clustername says which cluster's machines, disks and ports are this program's on a virtax account.
package clustername

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Get is the name said, or else the UID of the kube-system namespace, which no other cluster has. A shared default
// would let two installs delete each other's machines.
func Get(ctx context.Context, said string, client kubernetes.Interface) (string, error) {
	if said != "" {
		return said, nil
	}
	uid, err := UID(ctx, client)
	if err != nil {
		return "", fmt.Errorf("CLUSTER_NAME is not set, and the cluster could not be told apart: %w", err)
	}
	return uid, nil
}

// UID is the UID of the kube-system namespace.
func UID(ctx context.Context, client kubernetes.Interface) (string, error) {
	system, err := client.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the kube-system namespace: %w", err)
	}
	return string(system.UID), nil
}
