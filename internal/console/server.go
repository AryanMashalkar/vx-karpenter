package console

import (
	"crypto/subtle"
	"encoding/json"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
)

// Server serves the page, the stream of states and the actions.
type Server struct {
	Token   string
	Options Options
	Hosts   []string // the host names a request may be for: keeps a page elsewhere from reaching us through its own name
	Client  kubernetes.Interface
	Images  []string // what a new pod machine may run; the first is the default
	MaxVMs  int
	Timeout time.Duration // for one action
	Exec    Exec
	Web     fs.FS

	hub      hub
	creating sync.Mutex
}

// Handler gives the server's routes. Everything under /api/ needs the token; the page itself holds nothing of the
// cluster.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/stream", s.stream)
	api.HandleFunc("GET /api/logs", s.logs)
	api.HandleFunc("POST /api/scale", s.scale)
	api.HandleFunc("POST /api/machines", s.machine)
	api.HandleFunc("POST /api/delete", s.remove)
	api.HandleFunc("POST /api/exec", s.exec)
	pages := http.FileServerFS(s.Web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = strings.Trim(r.Host, "[]")
		}
		if !slices.Contains(s.Hosts, host) {
			refuse(w, http.StatusForbidden, "this console is not served under that name")
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-cache")
			pages.ServeHTTP(w, r)
			return
		}
		h.Set("Cache-Control", "no-store")
		if !sameOrigin(r) {
			refuse(w, http.StatusForbidden, "requests from other pages are refused")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-VX-Token")), []byte(s.Token)) != 1 || s.Token == "" {
			refuse(w, http.StatusUnauthorized, "open the address vx-console printed: it carries this run's token")
			return
		}
		if r.Method == http.MethodPost {
			if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
				refuse(w, http.StatusUnsupportedMediaType, "send application/json")
				return
			}
		}
		api.ServeHTTP(w, r)
	})
}

// sameOrigin says whether the request is from our own page, or from no page at all.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

func refuse(w http.ResponseWriter, status int, why string) {
	reply(w, status, map[string]string{"error": why})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type message struct {
	event string
	data  []byte
}

// hub passes messages to who is listening, and keeps the last state for who comes later.
type hub struct {
	mu        sync.Mutex
	listeners map[chan message]bool
	state     []byte // the last state, without its time
	last      *message
}

func (h *hub) subscribe() (chan message, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := make(chan message, 64)
	if h.listeners == nil {
		h.listeners = map[chan message]bool{}
	}
	h.listeners[c] = true
	if h.last != nil {
		c <- *h.last
	}
	return c, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.listeners, c)
	}
}

// send gives the message to every listener. One that is too far behind is dropped: it connects again and is given
// the state as it then is. The lock is held.
func (h *hub) send(m message) {
	for c := range h.listeners {
		select {
		case c <- m:
		default:
			delete(h.listeners, c)
			close(c)
		}
	}
}

type stateMessage struct {
	Now   int64           `json:"now"`
	State json.RawMessage `json:"state"`
}

// Publish tells the listeners of the state, if it is not the one they have.
func (s *Server) Publish(state State) {
	raw, err := json.Marshal(state)
	if err != nil {
		return
	}
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if string(raw) == string(h.state) {
		return
	}
	data, err := json.Marshal(stateMessage{time.Now().UnixMilli(), raw})
	if err != nil {
		return
	}
	h.state, h.last = raw, &message{"state", data}
	h.send(*h.last)
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	flush := http.NewResponseController(w)
	messages, stop := s.hub.subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	write := func(b ...[]byte) bool {
		for _, part := range b {
			if _, err := w.Write(part); err != nil {
				return false
			}
		}
		return flush.Flush() == nil
	}
	if !write([]byte(": vx-console\n\n")) {
		return
	}
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			if !write([]byte(": beat\n\n")) {
				return
			}
		case m, ok := <-messages:
			if !ok || !write([]byte("event: "+m.event+"\ndata: "), m.data, []byte("\n\n")) {
				return
			}
		}
	}
}
