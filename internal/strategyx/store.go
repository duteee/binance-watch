package strategyx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// StrategyStore 策略持久化接口：当前实现为 JSON 文件目录，
// 后续换 DB 只需换实现，上层（API/LiveRunner）无感知。
type StrategyStore interface {
	List() ([]*Strategy, error)
	Get(id string) (*Strategy, error) // 返回独立副本
	Create(s *Strategy) error         // 同名策略已存在时返回 os.ErrExist
	Save(s *Strategy) error           // 新建或更新；version/时间戳由实现维护
	Delete(id string) error
}

// FileStore 策略文件存储：configs/strategies/<id>.json，原子写（临时文件+rename）。
type FileStore struct {
	dir string
	mu  sync.Mutex
}

func NewFileStore(dir string) (*FileStore, error) {
	if dir == "" {
		dir = "configs/strategies"
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	return &FileStore{dir: dir}, nil
}

func (fs *FileStore) path(id string) string { return filepath.Join(fs.dir, id+".json") }

func sanitizeID(id string) error {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return fmt.Errorf("invalid strategy id %q", id)
	}
	return nil
}

func readStrategyFile(path string) (*Strategy, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Strategy
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return &s, nil
}

func (fs *FileStore) List() ([]*Strategy, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	entries, err := os.ReadDir(fs.dir)
	if err != nil {
		return nil, err
	}
	var out []*Strategy
	var firstErr error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		s, err := readStrategyFile(filepath.Join(fs.dir, e.Name()))
		if err != nil {
			if firstErr == nil {
				firstErr = err // 坏文件不阻塞其余策略加载，错误向调用方报告
			}
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, firstErr
}

func (fs *FileStore) Get(id string) (*Strategy, error) {
	if err := sanitizeID(id); err != nil {
		return nil, err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return readStrategyFile(fs.path(id))
}

func (fs *FileStore) Create(s *Strategy) error {
	return fs.save(s, true)
}

// Save 校验后落盘：version 自增（新建为 1），CreatedAt/UpdatedAt 由存储维护。
func (fs *FileStore) Save(s *Strategy) error {
	return fs.save(s, false)
}

func (fs *FileStore) save(s *Strategy, createOnly bool) error {
	if err := s.ValidateLiveTimeframe(); err != nil {
		return err
	}
	if err := sanitizeID(s.ID); err != nil {
		return err
	}
	if _, err := Compile(s); err != nil {
		return fmt.Errorf("invalid strategy: %w", err)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	now := time.Now()
	existing, err := readStrategyFile(fs.path(s.ID))
	switch {
	case os.IsNotExist(err):
		s.Version = 1
		s.CreatedAt = now
	case err != nil:
		return err
	case createOnly:
		return fmt.Errorf("strategy %q: %w", s.ID, os.ErrExist)
	default:
		s.Version = existing.Version + 1
		s.CreatedAt = existing.CreatedAt
	}
	s.UpdatedAt = now
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := fs.path(s.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, fs.path(s.ID))
}

func (fs *FileStore) Delete(id string) error {
	if err := sanitizeID(id); err != nil {
		return err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return os.Remove(fs.path(id))
}
