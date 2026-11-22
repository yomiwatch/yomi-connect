package dns

import (
	"context"
	"sync"
)

// Memory is een in-memory Provider voor tests en lokaal gebruik.
type Memory struct {
	mu  sync.Mutex
	a   map[string]string
	txt map[string][]string
}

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
	m.txt[name] = append(m.txt[name], value)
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

// A geeft het A-record voor name, of "".
func (m *Memory) A(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.a[name]
}

// TXT geeft een kopie van de TXT-waarden voor name.
func (m *Memory) TXT(name string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.txt[name]...)
}
