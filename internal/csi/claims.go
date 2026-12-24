package csi

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Claims finds the disk behind a volume claim.
type Claims struct{ Client kubernetes.Interface }

// Disk gives the virtax disk of the claim's volume.
func (c Claims) Disk(ctx context.Context, namespace, claim string) (string, error) {
	pvc, err := c.Client.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, claim, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if pvc.Spec.VolumeName == "" {
		return "", fmt.Errorf("claim %s/%s has no volume yet", namespace, claim)
	}
	pv, err := c.Client.CoreV1().PersistentVolumes().Get(ctx, pvc.Spec.VolumeName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != DriverName {
		return "", fmt.Errorf("volume %s is not a virtax disk", pv.Name)
	}
	return pv.Spec.CSI.VolumeHandle, nil
}
