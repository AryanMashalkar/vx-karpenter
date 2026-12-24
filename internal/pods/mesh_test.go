package pods

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestANewPodsMachineIsJoinedToTheServicesUntilItWorks(t *testing.T) {
	p, _, _ := setup(t)
	p.Retry = time.Millisecond
	joined := make(chan string, 1)
	tries := 0
	p.Join = func(_ context.Context, machine, namespace string) error {
		if tries++; tries < 3 {
			return errors.New("not up yet")
		}
		joined <- machine + " " + namespace
		return nil
	}
	if err := p.CreatePod(context.Background(), pod()); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-joined:
		if got != "default-web-0b1c2d3e default" {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("never joined")
	}
}

func TestAJoinIsNotGivenUpAndIsCheckedAgain(t *testing.T) {
	p, _, _ := setup(t)
	p.Retry, p.Recheck = time.Millisecond, 2*time.Millisecond
	calls := make(chan bool, 1000)
	tries := 0
	p.Join = func(context.Context, string, string) error {
		tries++
		select {
		case calls <- tries > 20:
		default:
		}
		if tries <= 20 || tries == 23 { // long to come up, and lost once more later
			return errors.New("not up")
		}
		return nil
	}
	if err := p.CreatePod(context.Background(), pod()); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		select {
		case <-calls:
		case <-time.After(time.Second):
			t.Fatal("no longer looked at")
		}
	}
	p.DeletePod(context.Background(), pod())
}
