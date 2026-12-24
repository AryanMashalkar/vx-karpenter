package main

import (
	"slices"
	"testing"
	"time"
)

func TestWhatPointIsToBeMade(t *testing.T) {
	env := func(name string) string { return map[string]string{"VIRTAX_NETWORK": "net_env"}[name] }
	got, timeout, err := pointConfig(nil, env)
	if err != nil {
		t.Fatal(err)
	}
	if got.Network != "net_env" || got.CPUs != 2 || got.Memory != 2<<30 || timeout != 15*time.Minute || !slices.Equal(got.Images, []string{}) {
		t.Fatalf("%+v %v", got, timeout)
	}
	// A name used twice would be refused by k3s, which keeps a password for each node's name.
	if again, _, _ := pointConfig(nil, env); got.Name == "" || again.Name == got.Name {
		t.Fatalf("names %q and %q", got.Name, again.Name)
	}
	got, _, err = pointConfig([]string{"--network", "net_1", "--memory", "1Gi", "--cpus", "4", "--image", "a:1", "--image", "b:2", "--name", "mine", "--server", "10.0.0.2", "--node-image", "k3s:v1"}, env)
	if err != nil || got.Network != "net_1" || got.Memory != 1<<30 || got.CPUs != 4 || got.Name != "mine" || got.Server != "10.0.0.2" || got.NodeImage != "k3s:v1" || !slices.Equal(got.Images, []string{"a:1", "b:2"}) {
		t.Fatalf("%+v %v", got, err)
	}
	for _, wrong := range [][]string{{"--memory", "lots"}, {"--memory", "-1Gi"}, {"--cpus", "0"}, {"stray"}} {
		if _, _, err := pointConfig(wrong, env); err == nil {
			t.Errorf("%q was taken", wrong)
		}
	}
	if _, _, err := pointConfig(nil, func(string) string { return "" }); err == nil {
		t.Error("no network, and no error")
	}
}
