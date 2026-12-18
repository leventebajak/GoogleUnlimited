package media

import (
	"os"
	"sync"
	"time"
)

// Readiness is the result of one non-blocking readiness probe.
type Readiness int

const (
	Ready Readiness = iota
	Wait
	NotFound
)

// ReadyProbe decides whether a file is complete enough to upload without
// blocking: a file is ready when it is non-empty, not growing (unchanged since the
// previous probe, or untouched for 10 s), and, if it changed in the last minute,
// not held open for writing by another program.
type ReadyProbe struct {
	mu   sync.Mutex
	prev map[string]int64
	// Now and Locked can be replaced in tests.
	Now    func() time.Time
	Locked func(path string) bool
}

func NewReadyProbe() *ReadyProbe {
	return &ReadyProbe{prev: map[string]int64{}, Now: time.Now, Locked: LockedForWrite}
}

func (r *ReadyProbe) Probe(path string) Readiness {
	r.mu.Lock()
	defer r.mu.Unlock()
	fi, err := os.Stat(path)
	if err != nil {
		delete(r.prev, path)
		return NotFound
	}
	size := fi.Size()
	if size <= 0 {
		return Wait
	}
	age := r.Now().Sub(fi.ModTime())
	prev, seen := r.prev[path]
	if age < 10*time.Second && !(seen && prev == size) {
		r.prev[path] = size
		return Wait
	}
	if age < time.Minute && r.Locked(path) {
		r.prev[path] = size
		return Wait
	}
	delete(r.prev, path)
	return Ready
}

// Forget drops the probe's memory of path.
func (r *ReadyProbe) Forget(path string) {
	r.mu.Lock()
	delete(r.prev, path)
	r.mu.Unlock()
}
