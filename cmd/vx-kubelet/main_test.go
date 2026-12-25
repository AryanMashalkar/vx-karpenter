package main

import (
	"context"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestTheRelayAndWatcherAreGivenTheirTokensAndKeptUpToDate(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	for _, token := range []string{"first", "first", "second"} {
		if err := publish(ctx, client, "vx-system", token, "watch-"+token); err != nil {
			t.Fatal(err)
		}
		s, err := client.CoreV1().Secrets("vx-system").Get(ctx, "vx-mesh", metav1.GetOptions{})
		if err != nil || string(s.Data["token"]) != token || string(s.Data["watch-token"]) != "watch-"+token {
			t.Fatal(s, err)
		}
	}
}

// The watcher must not take what every pod machine can read.
func TestTheWatcherReadsItsOwnKey(t *testing.T) {
	for file, key := range map[string]string{"../../deploy/sleep.yaml": "key: watch-token", "../../deploy/karpenter.yaml": "", "../../deploy/install.yaml": "key: token}"} {
		b, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(b), key) {
			t.Fatal(file, key, err)
		}
	}
}
