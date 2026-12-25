// vx-console serves a page that shows the cluster as it is: the point, the nodes restored from it and the pods that
// are machines, and lets whoever holds this run's token scale a demo deployment, make and delete pods of the demo
// namespace, and read logs and run commands in them.
//
// It needs a kubeconfig, or to run inside the cluster (deploy/console.yaml). It is given no virtax credential.
//
//	vx-console                              serve on 127.0.0.1:8484
//	vx-console record -url URL -out FILE    write what a running console shows, for ?replay
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/AryanMashalkar/vx-karpenter/internal/console"
	"github.com/AryanMashalkar/vx-karpenter/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args, run := os.Args[1:], serve
	if len(args) > 0 && args[0] == "record" {
		args, run = args[1:], record
	}
	if err := run(ctx, args); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Fatal(err)
	}
}

func record(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("vx-console record", flag.ContinueOnError)
	url := flags.String("url", "http://127.0.0.1:8484", "the console to record")
	token := flags.String("token", os.Getenv("VX_CONSOLE_TOKEN"), "its token (or VX_CONSOLE_TOKEN)")
	out := flags.String("out", "recording.jsonl", "the file to write")
	length := flags.Duration("duration", 0, "how long; 0 records until interrupted")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *length > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *length)
		defer cancel()
	}
	// The recording holds pods' names and what was read from them.
	f, err := os.OpenFile(*out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(console.Record(ctx, *url, *token, f), f.Close())
}

func serve(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("vx-console", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8484", "address to serve on")
	remote := flags.Bool("allow-remote", false, "serve on an address that other computers can reach (the token is then all that stands between them and the actions)")
	hosts := flags.String("allow-host", "", "more host names the page may be asked for under, comma separated")
	kubeconfig := flags.String("kubeconfig", os.Getenv("KUBECONFIG"), "kubeconfig; empty inside the cluster")
	namespace := flags.String("namespace", "vx-demo", "the demo namespace: the only one where anything can be done")
	deployment := flags.String("deployment", "work", "the deployment that is scaled")
	replicas := flags.Int("max-replicas", 4, "the most it can be scaled to")
	images := flags.String("vm-images", "docker.io/library/busybox:1.37", "images a new pod machine may run, comma separated")
	machines := flags.Int("max-vms", 6, "the most pod machines made from the page at once")
	node := flags.String("virtual-node", "virtax", "vx-kubelet's node")
	every := flags.Duration("poll", 500*time.Millisecond, "how often the cluster is read")
	if err := flags.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) && !*remote {
		return fmt.Errorf("%s is not a loopback address: give -allow-remote if that is meant", *listen)
	}
	if *replicas < 0 || *replicas > 100 {
		return errors.New("-max-replicas is from 0 to 100")
	}
	config, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	if err != nil {
		return err
	}
	config.QPS, config.Burst = 50, 100
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	token := hex.EncodeToString(secret)
	allowed := []string{"127.0.0.1", "localhost", "::1"}
	if host != "" {
		allowed = append(allowed, host)
	}
	if *hosts != "" {
		allowed = append(allowed, strings.Split(*hosts, ",")...)
	}
	options := console.Options{Namespace: *namespace, Deployment: *deployment, MaxReplicas: int32(*replicas), VirtualNode: *node, Started: time.Now(), Every: *every}
	server := &console.Server{Token: token, Options: options, Hosts: allowed, Client: client,
		Images: strings.Split(*images, ","), MaxVMs: *machines, Timeout: 30 * time.Second,
		Exec: console.PodExec(config, client), Web: web.Files()}
	go server.Watch(ctx, &console.Collector{Client: client, Dynamic: dyn, Options: options}, *every)

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	// The token goes after '#', which a browser does not send anywhere.
	fmt.Printf("vx-console: open http://%s/#token=%s\n", listener.Addr(), token)
	serving := &http.Server{Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		serving.Close()
	}()
	if err := serving.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
