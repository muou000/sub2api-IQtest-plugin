package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type groupRun struct {
	GroupID   int64         `json:"group_id,string"`
	GroupName string        `json:"group_name"`
	Results   []checkResult `json:"results"`
	Error     string        `json:"error,omitempty"`
}

type runRecord struct {
	StartedAt   time.Time     `json:"started_at"`
	CompletedAt time.Time     `json:"completed_at"`
	Groups      []groupRun    `json:"groups,omitempty"`
	Results     []checkResult `json:"results,omitempty"`
	Error       string        `json:"error,omitempty"`
}

type historyData struct {
	Version         int         `json:"version"`
	LastCompletedAt time.Time   `json:"last_completed_at"`
	Records         []runRecord `json:"records"`
}

type historyStore struct {
	path string
	mu   sync.RWMutex
	data historyData
}

func openHistory(path string, cutoff time.Time) (*historyStore, error) {
	store := &historyStore{path: path, data: historyData{Version: 1, Records: []runRecord{}}}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		var existing historyData
		if json.Unmarshal(raw, &existing) != nil || existing.Version != 1 {
			return nil, errors.New("历史文件格式不正确")
		}
		store.data = existing
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("读取历史文件: %w", err)
	}
	sortRecords(store.data.Records)
	store.data.Records = append([]runRecord{}, activeRecords(store.data.Records, cutoff)...)
	if err := writeHistory(path, store.data); err != nil {
		return nil, fmt.Errorf("初始化历史文件: %w", err)
	}
	return store, nil
}

func (s *historyStore) latestCompleted() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.LastCompletedAt
}

func (s *historyStore) add(record runRecord, cutoff time.Time) error {
	s.mu.Lock()
	records := activeRecords(s.data.Records, cutoff)
	next := historyData{Version: 1, LastCompletedAt: record.CompletedAt, Records: make([]runRecord, 0, len(records)+1)}
	next.Records = append(next.Records, record)
	next.Records = append(next.Records, records...)
	sortRecords(next.Records)
	s.data = next
	s.mu.Unlock()
	return writeHistory(s.path, next)
}

func (s *historyStore) page(cutoff time.Time, page int) ([]runRecord, int, int) {
	return s.groupPage(cutoff, page, 0)
}

func (s *historyStore) groupPage(cutoff time.Time, page int, groupID int64) ([]runRecord, int, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	records := activeRecords(s.data.Records, cutoff)
	if groupID > 0 {
		filtered := make([]runRecord, 0)
		for _, record := range records {
			for _, group := range record.Groups {
				if group.GroupID == groupID {
					filtered = append(filtered, runRecord{
						StartedAt: record.StartedAt, CompletedAt: record.CompletedAt, Groups: []groupRun{group},
					})
					break
				}
			}
		}
		records = filtered
	}
	if len(records) == 0 {
		return []runRecord{}, 1, 0
	}
	lastPage := (len(records)-1)/historyPageSize + 1
	page = max(1, min(page, lastPage))
	start := (page - 1) * historyPageSize
	end := min(start+historyPageSize, len(records))
	return records[start:end], page, len(records)
}

func activeRecords(records []runRecord, cutoff time.Time) []runRecord {
	end := sort.Search(len(records), func(i int) bool { return records[i].CompletedAt.Before(cutoff) })
	return records[:end]
}

func sortRecords(records []runRecord) {
	sort.SliceStable(records, func(i, j int) bool { return records[i].CompletedAt.After(records[j].CompletedAt) })
}

func writeHistory(path string, data historyData) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".iqtest-history-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
