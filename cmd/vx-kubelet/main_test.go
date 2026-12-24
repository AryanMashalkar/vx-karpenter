package main

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestTheRelayIsGivenTheTokenAndKeptUpToDate(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	for _, token := range []string{"first", "first", "second"} {
		if err := publish(ctx, client, "vx-system", token); err != nil {
			t.Fatal(err)
		}
		s, err := client.CoreV1().Secrets("vx-system").Get(ctx, "vx-mesh", metav1.GetOptions{})
		if err != nil || string(s.Data["token"]) != token {
			t.Fatal(s, err)
		}
	}
}
