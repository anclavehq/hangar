package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

const absent = ""

type keyModel struct {
	allowed map[string]bool
}

type model struct {
	mu    sync.Mutex
	keys  map[string]*keyModel
	sizes map[string]int64
}

func newModel() *model {
	return &model{keys: map[string]*keyModel{}, sizes: map[string]int64{absent: 0}}
}

func (m *model) entry(key string) *keyModel {
	k, ok := m.keys[key]
	if !ok {
		k = &keyModel{allowed: map[string]bool{absent: true}}
		m.keys[key] = k
	}
	return k
}

func (m *model) begin(key, outcome string, size int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.sizes[outcome] = size
	m.entry(key).allowed[outcome] = true
}

func (m *model) ack(key, outcome string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.entry(key).allowed = map[string]bool{outcome: true}
}

func (m *model) known(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := m.entry(key)
	if len(k.allowed) != 1 {
		return "", false
	}
	for outcome := range k.allowed {
		return outcome, true
	}
	return "", false
}

func (m *model) settle(key, observed string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := m.entry(key)
	if !k.allowed[observed] {
		return fmt.Errorf("%s: observed %s, allowed %s", key, describe(observed), describeSet(k.allowed))
	}
	k.allowed = map[string]bool{observed: true}
	return nil
}

func (m *model) size(outcome string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sizes[outcome]
}

func (m *model) sortedKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	keys := make([]string, 0, len(m.keys))
	for k := range m.keys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func describe(outcome string) string {
	if outcome == absent {
		return "absent"
	}
	return outcome[:12]
}

func describeSet(set map[string]bool) string {
	items := make([]string, 0, len(set))
	for o := range set {
		items = append(items, describe(o))
	}
	sort.Strings(items)
	return "{" + strings.Join(items, ", ") + "}"
}
