package mesh

// Watching says which addresses were sent something, on a real node, where Service traffic to pod machines passes.
// vx-kubelet connects, shows the watch token, and then both sides send a line at every Beat: vx-kubelet the addresses
// to watch, the watcher those of them that were sent something since its last line, or that have a connection open,
// separated by spaces.

import (
	"bufio"
	"context"
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	WatchPort = 15003 // where a watcher listens on its node
	Beat      = 200 * time.Millisecond
	// A side that has said nothing for this long is gone.
	quiet = 3 * time.Second
	// No more addresses than this are watched, and no line may be longer than longestLine.
	maxWatched  = 1024
	longestLine = 64 << 10
)

// Counters counts, in the kernel, what is sent to addresses.
type Counters interface {
	// Watch sets the addresses that are counted.
	Watch(addresses []string) error
	// Seen gives the watched addresses that were sent something since it was last asked, or that have a TCP
	// connection open.
	Seen() ([]string, error)
}

// Watcher runs on a real node.
type Watcher struct {
	Token    string
	Counters Counters

	one     sync.Mutex // of Counters and current
	current net.Conn   // the one connection that is listened to
}

// Serve takes vx-kubelet's connections until the listener is closed.
func (w *Watcher) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			if err := w.serve(c); err != nil {
				log.Printf("watch: %v", err)
			}
		}()
	}
}

func (w *Watcher) serve(c net.Conn) error {
	defer c.Close()
	from := bufio.NewReaderSize(c, longestLine)
	// A line that does not fit in the reader ends the connection.
	read := func() (string, error) {
		line, err := from.ReadSlice('\n')
		return string(line), err
	}
	c.SetReadDeadline(time.Now().Add(quiet))
	token, err := read()
	if err != nil || subtle.ConstantTimeCompare([]byte(strings.TrimSuffix(token, "\n")), []byte(w.Token)) != 1 {
		return fmt.Errorf("%s did not show the token", c.RemoteAddr())
	}
	// One controller at a time, and the newest: the one before it may not yet know that it is gone.
	w.one.Lock()
	if w.current != nil {
		w.current.Close()
	}
	w.current = c
	w.one.Unlock()
	done := make(chan struct{})
	defer close(done)
	failed := make(chan error, 1)
	go func() {
		for {
			c.SetReadDeadline(time.Now().Add(quiet))
			line, err := read()
			// Also when the list is the same: what counts may have lost its rules meanwhile.
			if err == nil {
				addresses := strings.Fields(line)
				w.one.Lock()
				if w.current == c {
					err = w.Counters.Watch(addresses[:min(len(addresses), maxWatched)])
				}
				w.one.Unlock()
			}
			if err != nil {
				failed <- err
				return
			}
		}
	}()
	beat := time.NewTicker(Beat)
	defer beat.Stop()
	for {
		select {
		case err := <-failed:
			return err
		case <-beat.C:
		}
		w.one.Lock()
		seen, err := w.Counters.Seen()
		w.one.Unlock()
		if err != nil {
			return err
		}
		c.SetWriteDeadline(time.Now().Add(quiet))
		if _, err := fmt.Fprintln(c, strings.Join(seen, " ")); err != nil {
			return err
		}
	}
}

// Watch has the watcher at address watch what watched gives, and calls seen with each of its lines, the first
// included, until the connection is lost or ctx ends.
func Watch(ctx context.Context, address, token string, watched func() []string, seen func([]string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c, err := (&net.Dialer{Timeout: quiet}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer c.Close()
	context.AfterFunc(ctx, func() { c.Close() })
	c.SetWriteDeadline(time.Now().Add(quiet))
	if _, err := fmt.Fprintln(c, token); err != nil {
		return err
	}
	go func() {
		defer c.Close()
		for ctx.Err() == nil {
			c.SetWriteDeadline(time.Now().Add(quiet))
			if _, err := fmt.Fprintln(c, strings.Join(watched(), " ")); err != nil {
				return
			}
			time.Sleep(Beat)
		}
	}()
	from := bufio.NewReader(c)
	for {
		c.SetReadDeadline(time.Now().Add(quiet))
		line, err := from.ReadString('\n')
		if err != nil {
			return err
		}
		seen(strings.Fields(line))
	}
}
