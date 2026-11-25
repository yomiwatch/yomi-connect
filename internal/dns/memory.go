package dns

import (
	"context"
	"slices"
	"sync"
)

// Memory is an in-memory Provider for tests and local use.
type Memory struct {
	mu  sync.Mutex
	a   map[string]string
	txt map[string][]string
}

// NewMemory creates an empty Memory provider.
func NewMemory() *Memory {
	return &Memory{a: map[string]string{}, txt: map[string][]string{}}
}

func (m *Memory) SetA(_ context.Context, name, ip string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.a[name] = ip
	return nil
}

func (m *Memory) SetTXT(_ context.Context, name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	vals := m.txt[name]
	if slices.Contains(vals, value) {
		return nil
	}
	if len(vals) >= MaxTXT {
		return ErrTooManyTXT
	}
	m.txt[name] = append(vals, value)
	return nil
}

func (m *Memory) DeleteTXT(_ context.Context, name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var rest []string
	for _, v := range m.txt[name] {
		if v != value {
			rest = append(rest, v)
		}
	}
	if len(rest) == 0 {
		delete(m.txt, name)
	} else {
		m.txt[name] = rest
	}
	return nil
}

func (m *Memory) DeleteA(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.a, name)
	return nil
}

func (m *Memory) ClearTXT(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.txt, name)
	return nil
}

// A returns the A record for name, or "".
func (m *Memory) A(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.a[name]
}

// TXT returns a copy of the TXT values for name.
func (m *Memory) TXT(name string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.txt[name]...)
}
