package console

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRecord(t *testing.T) {
	f := newFixture(t)
	f.server.Publish(State{Cluster: Cluster{Namespace: "vx-demo"}})
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	go func() {
		time.Sleep(200 * time.Millisecond)
		f.server.Publish(State{Cluster: Cluster{Namespace: "vx-demo", Replicas: 1}})
	}()
	if err := Record(ctx, f.http.URL, token, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines: %s", len(lines), out.String())
	}
	var head Header
	if err := json.Unmarshal([]byte(lines[0]), &head); err != nil || head.Format != Format || head.Sample {
		t.Fatalf("%v %+v", err, head)
	}
	var last Entry
	if err := json.Unmarshal([]byte(lines[2]), &last); err != nil || last.Event != "state" || last.At < 100 {
		t.Fatalf("%v %+v", err, last)
	}
}

func TestRecordRefused(t *testing.T) {
	f := newFixture(t)
	if err := Record(t.Context(), f.http.URL, "wrong", &bytes.Buffer{}); err == nil {
		t.Error("a wrong token records nothing, and says so")
	}
}
