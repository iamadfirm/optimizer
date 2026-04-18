package upload

import "sync"

type Session struct {
	ID             string
	UserUUID       string
	Context        string
	FileName       string
	FileSize       int64
	MimeType       string
	TotalChunks    int
	ChunkSize      int64
	ReceivedChunks map[int]bool
	ScratchDir     string
	mu             sync.Mutex
}

func (s *Session) MarkReceived(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ReceivedChunks[n] = true
	return len(s.ReceivedChunks)
}

func (s *Session) Received() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ReceivedChunks)
}

type Store struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

func NewStore() *Store {
	return &Store{sessions: make(map[string]*Session)}
}

func (s *Store) Create(sess *Session) {
	s.mu.Lock()
	s.sessions[sess.ID] = sess
	s.mu.Unlock()
}

func (s *Store) Get(id string) *Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessions[id]
}

func (s *Store) Delete(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}
