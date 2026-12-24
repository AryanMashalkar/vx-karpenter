package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/AryanMashalkar/vx-karpenter/internal/clustername"
	"github.com/AryanMashalkar/vx-karpenter/internal/jointoken"
	"github.com/AryanMashalkar/vx-karpenter/internal/point"
	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

// pointConfig reads the arguments of "vx-karpenter point".
func pointConfig(args []string, env func(string) string) (point.Config, time.Duration, error) {
	c := point.Config{}
	images := list{}
	flags := flag.NewFlagSet("vx-karpenter point", flag.ContinueOnError)
	flags.StringVar(&c.Network, "network", env("VIRTAX_NETWORK"), "the virtax network the cluster's nodes are on (or VIRTAX_NETWORK)")
	flags.StringVar(&c.Name, "name", "", "of the machine, node and point; vx-point- and random letters unless given")
	flags.StringVar(&c.Server, "server", "", "the k3s server's address on that network; the control-plane node's internal address unless given")
	flags.StringVar(&c.NodeImage, "node-image", "", "the k3s image of nodes; rancher/k3s of the cluster's version unless given")
	cpus := flags.Uint("cpus", 2, "processors of each node")
	memory := flags.String("memory", "2Gi", "memory of each node")
	flags.Var(&images, "image", "an image nodes are to have already; give it once for each")
	timeout := flags.Duration("timeout", 15*time.Minute, "how long it may all take")
	if err := flags.Parse(args); err != nil {
		return c, 0, err
	}
	if flags.NArg() > 0 {
		return c, 0, fmt.Errorf("not understood: %q", flags.Args())
	}
	size, err := resource.ParseQuantity(*memory)
	if err != nil || size.Value() <= 0 {
		return c, 0, fmt.Errorf("--memory %q is not a size, such as 2Gi", *memory)
	}
	if *cpus == 0 || *cpus > 1024 {
		return c, 0, fmt.Errorf("--cpus %d is not a number of processors", *cpus)
	}
	if c.Network == "" {
		return c, 0, errors.New("say --network or set VIRTAX_NETWORK")
	}
	if c.Name == "" {
		c.Name = "vx-point-" + strings.ToLower(rand.Text()[:6])
	}
	c.CPUs, c.Memory, c.Images = uint32(*cpus), uint64(size.Value()), images
	return c, *timeout, nil
}

// makePoint makes a point and prints its id, alone, on standard output.
func makePoint(args []string) error {
	config, timeout, err := pointConfig(args, os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// KUBECONFIG, or ~/.kube/config, as kubectl reads it. It must be able to make secrets in kube-system.
	rest, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		return err
	}
	kube, err := kubernetes.NewForConfig(rest)
	if err != nil {
		return err
	}
	if err := config.FromCluster(ctx, kube); err != nil {
		return err
	}
	cluster, err := clustername.Get(ctx, os.Getenv("CLUSTER_NAME"), kube)
	if err != nil {
		return err
	}
	machines, err := virtax.Dial(os.Getenv("VIRTAX_API"), os.Getenv("VIRTAX_API_KEY"), cluster, []byte(os.Getenv("VIRTAX_CA")))
	if err != nil {
		return err
	}
	if err := machines.CheckNetwork(ctx, config.Network); err != nil {
		return err
	}
	objects, err := client.New(rest, client.Options{Scheme: scheme.Scheme})
	if err != nil {
		return err
	}
	tokens, err := jointoken.New(objects, rest)
	if err != nil {
		return err
	}
	maker := &point.Maker{Machines: machines, Tokens: tokens, Kube: kube, Log: log.Printf, Poll: 500 * time.Millisecond}
	id, err := maker.Make(ctx, config)
	if err != nil {
		return err
	}
	fmt.Println(id)
	return nil
}
