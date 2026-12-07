package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// jsonMarshal / jsonUnmarshal 集中 JSON 编解码（cloneState 使用）。
func jsonMarshal(v any) ([]byte, error)   { return json.Marshal(v) }
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// Store 带互斥锁与 JSON 文件持久化的状态存储。
// 所有写操作经过 mutate：加锁 → 领域函数修改 → 原子落盘；
// 读操作返回深拷贝快照，HTTP handler 不直接持有内部指针。
type Store struct {
	mu    sync.RWMutex
	path  string
	state *State
	// Clock 可在测试中替换为固定时钟。
	Clock func() time.Time
}

// OpenStore 打开数据文件；不存在则写入种子数据并首次落盘。
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, Clock: time.Now}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		st := &State{}
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("数据文件 %s 解析失败: %w", path, err)
		}
		if st.Counters == nil {
			st.Counters = map[string]int{}
		}
		if st.Policy.RelaxOrder == "" {
			st.Policy = DefaultPolicy()
		}
		if st.Events == nil {
			st.Events = []*Event{}
		}
		s.state = st
		return s, nil
	case os.IsNotExist(err):
		s.state = Seed(time.Now())
		if err := s.persistLocked(); err != nil {
			return nil, fmt.Errorf("初始化数据文件失败: %w", err)
		}
		return s, nil
	default:
		return nil, err
	}
}

// persistLocked 原子写盘：先写 .tmp 再 rename。调用方需持有写锁（或初始化阶段无并发）。
func (s *Store) persistLocked() error {
	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Snapshot 返回状态深拷贝。
func (s *Store) Snapshot() *State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneState(s.state)
}

// mutate 在写锁内执行领域变更并落盘，返回领域结果与最新快照。
func (s *Store) mutate(fn func(st *State, now time.Time) (any, error)) (any, *State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := fn(s.state, s.Clock())
	if err != nil {
		return nil, nil, err
	}
	if err := s.persistLocked(); err != nil {
		return nil, nil, err
	}
	return res, cloneState(s.state), nil
}

// Match 只读生成一张床的匹配报告。
func (s *Store) Match(bedID string) (*MatchReport, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	bed := findBed(s.state, bedID)
	if bed == nil {
		return nil, fmt.Errorf("%w: 床位 %s", ErrNotFound, bedID)
	}
	return BuildMatchReport(s.state, bed, s.Clock()), nil
}

// Events 返回最近 limit 条事件（按时间正序的切片中取尾部），深拷贝。
func (s *Store) Events(limit int) []*Event {
	snap := s.Snapshot()
	if limit <= 0 || limit >= len(snap.Events) {
		return snap.Events
	}
	return snap.Events[len(snap.Events)-limit:]
}

// Reset 恢复演示种子数据。
func (s *Store) Reset() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = Seed(s.Clock())
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	return cloneState(s.state), nil
}
