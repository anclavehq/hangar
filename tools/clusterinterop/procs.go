package main

import (
	"log"
	"sync"
)

// running tracks the nodes a scenario started, so a scenario that fails from any goroutine stops
// them before the harness exits instead of leaving them bound to their ports.
var running = &nodeSet{procs: map[*nodeProc]struct{}{}}

type nodeSet struct {
	mu    sync.Mutex
	procs map[*nodeProc]struct{}
}

func (s *nodeSet) add(p *nodeProc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.procs[p] = struct{}{}
}

func (s *nodeSet) remove(p *nodeProc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.procs, p)
}

func (s *nodeSet) killAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.procs {
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
	}
}

func fatalf(format string, args ...any) {
	running.killAll()
	log.Fatalf(format, args...)
}
