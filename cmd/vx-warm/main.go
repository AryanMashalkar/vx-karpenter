// vx-warm is the demo of forked pods: a program that is slow to start for an honest reason. It builds a search index
// in memory (an inverted index and a vector for every document) before it says it is ready, as a model or a cache
// being loaded would. Nothing sleeps.
//
// GET / says when this program started and how long it warmed up, which a copy of its memory keeps; a number drawn
// when it started, which a copy keeps too; and a number drawn now, the host name and the addresses, which are the
// copy's own. GET /?search also queries the index again, which reads all of it.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	words      = 200    // in a document
	vocabulary = 50_000 // different words
	dimensions = 1024
	// rounds of hashing for each word of each document: what the warm-up spends its time on.
	rounds = 96
)

type index struct {
	postings map[uint32][]uint32
	vectors  []float32 // documents × dimensions
	docs     int
}

// word draws the nth word of the document.
func word(doc, n int) uint32 {
	// splitmix64
	x := uint64(doc)*words + uint64(n) + 0x9e3779b97f4a7c15
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return uint32((x ^ x>>31) % vocabulary)
}

// embed adds the word's features to the vector.
func embed(vector []float32, w uint32, rounds int) {
	var seed [4]byte
	binary.LittleEndian.PutUint32(seed[:], w)
	h := sha256.Sum256(seed[:])
	for range rounds {
		h = sha256.Sum256(h[:])
		at := binary.LittleEndian.Uint16(h[:]) % dimensions
		vector[at] += float32(int8(h[2])) / 128
	}
}

func build(docs, rounds, workers int, progress func(done int)) *index {
	ix := &index{postings: map[uint32][]uint32{}, vectors: make([]float32, docs*dimensions), docs: docs}
	var next, done atomic.Int64
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for d := int(next.Add(1)) - 1; d < docs; d = int(next.Add(1)) - 1 {
				for n := range words {
					embed(ix.vectors[d*dimensions:(d+1)*dimensions], word(d, n), rounds)
				}
				if progress != nil {
					progress(int(done.Add(1)))
				}
			}
		})
	}
	group.Wait()
	for d := range docs {
		for n := range words {
			w := word(d, n)
			if l := ix.postings[w]; len(l) == 0 || l[len(l)-1] != uint32(d) {
				ix.postings[w] = append(l, uint32(d))
			}
		}
	}
	return ix
}

// search gives the document nearest to the words.
func (ix *index) search(query []uint32, rounds int) (best int) {
	q := make([]float32, dimensions)
	for _, w := range query {
		embed(q, w, rounds)
	}
	top := float32(-1 << 30)
	for d := range ix.docs {
		var score float32
		for i, v := range ix.vectors[d*dimensions : (d+1)*dimensions] {
			score += v * q[i]
		}
		if score > top {
			best, top = d, score
		}
	}
	return best
}

// Report is what GET / answers.
type Report struct {
	Started     time.Time `json:"started"`
	WarmSeconds float64   `json:"warmSeconds"`
	Born        string    `json:"born"`  // drawn at start: the same in every copy of this memory
	Fresh       string    `json:"fresh"` // drawn now
	Hostname    string    `json:"hostname"`
	Addresses   []string  `json:"addresses"`
	Documents   int       `json:"documents"`
	Terms       int       `json:"terms"`
	Nearest     int       `json:"nearest"` // the answer to a fixed query, from the index
}

func random() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// addresses gives the machine's own, asked each time: a copy has another than it started with.
func addresses() []string {
	var out []string
	all, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			out = append(out, n.IP.String())
		}
	}
	return out
}

type app struct {
	started time.Time
	born    string
	ready   atomic.Pointer[warm]
}

type warm struct {
	ix      *index
	seconds float64
	nearest int
}

func fixedQuery() []uint32 { return []uint32{word(7, 0), word(7, 1), word(7, 2)} }

func (a *app) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w := a.ready.Load()
	if w == nil {
		http.Error(rw, "warming up", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/ready" {
		rw.Write([]byte("ok\n"))
		return
	}
	hostname, _ := os.Hostname()
	// ?search is a query of the index, which reads all of it: what the test loads the replicas with.
	nearest := w.nearest
	if r.URL.Query().Has("search") {
		nearest = w.ix.search(fixedQuery(), rounds)
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(Report{Started: a.started, WarmSeconds: w.seconds, Born: a.born, Fresh: random(),
		Hostname: hostname, Addresses: addresses(), Documents: w.ix.docs, Terms: len(w.ix.postings), Nearest: nearest})
}

func setting(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return otherwise
}

func main() {
	a := &app{started: time.Now(), born: random()}
	listener, err := net.Listen("tcp", ":8080")
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(http.Serve(listener, a)) }()
	docs := setting("WARM_DOCUMENTS", 40_000)
	log.Printf("warming up: indexing %d documents", docs)
	ix := build(docs, rounds, runtime.GOMAXPROCS(0), func(done int) {
		if done%(max(docs/10, 1)) == 0 {
			log.Printf("indexed %d of %d", done, docs)
		}
	})
	w := &warm{ix: ix, nearest: ix.search(fixedQuery(), rounds)}
	w.seconds = time.Since(a.started).Seconds()
	a.ready.Store(w)
	log.Printf("warm after %.1f s", w.seconds)
	select {}
}
