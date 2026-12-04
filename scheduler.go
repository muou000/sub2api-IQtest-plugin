package main

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"
)

type scheduler struct {
	cfg          config
	gateway      *gateway
	history      *historyStore
	probeGrouped func(context.Context) ([]groupRun, error)
	listGroups   func() ([]groupSummary, string)
	probeLogPath string
	mu           sync.RWMutex
	running      bool
	next         time.Time
}

type groupSummary struct {
	ID                  int64  `json:"id,string"`
	Name                string `json:"name"`
	SchedulableAccounts int    `json:"schedulable_accounts"`
}

type reportGroup struct {
	ID   int64  `json:"id,string"`
	Name string `json:"name"`
}

type historySnapshot struct {
	Models               []string      `json:"models"`
	IntervalSeconds      float64       `json:"interval_seconds"`
	HistoryWindowSeconds float64       `json:"history_window_seconds"`
	Running              bool          `json:"running"`
	NextRunAt            *time.Time    `json:"next_run_at,omitempty"`
	Records              []runRecord   `json:"records"`
	Page                 int           `json:"page"`
	PageSize             int           `json:"page_size"`
	TotalRuns            int           `json:"total_runs"`
	Groups               []reportGroup `json:"groups,omitempty"`
	Group                string        `json:"group,omitempty"`
}

func newScheduler(cfg config, gateway *gateway, history *historyStore, now time.Time) *scheduler {
	next := now.UTC()
	if last := history.latestCompleted(); !last.IsZero() && last.Add(cfg.interval).After(now) {
		next = last.Add(cfg.interval).UTC()
	}
	return &scheduler{cfg: cfg, gateway: gateway, history: history, next: next}
}

func (s *scheduler) loop(ctx context.Context) {
	for ctx.Err() == nil {
		s.mu.RLock()
		next := s.next
		s.mu.RUnlock()
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}

		started := time.Now().UTC()
		s.mu.Lock()
		s.running = true
		s.mu.Unlock()

		record := runRecord{StartedAt: started}
		if s.probeGrouped != nil {
			groups, err := s.probeGrouped(ctx)
			record.Groups = groups
			if err != nil {
				record.Error = "暂时无法读取宿主分组，请在下一轮观察。"
			} else if len(groups) == 0 {
				record.Error = "当前没有检测范围内的 OpenAI OAuth 分组。"
			}
		} else {
			record.Results = s.probeModels(ctx)
		}
		completed := time.Now().UTC()
		record.CompletedAt = completed
		if ctx.Err() == nil {
			if s.probeLogPath != "" {
				if err := writeProbeLog(s.probeLogPath, record); err != nil {
					log.Printf("保存降智检测诊断失败: %v", err)
				}
			}
			if err := s.history.add(record, completed.Add(-s.cfg.window)); err != nil {
				log.Printf("保存降智检测历史失败: %v", err)
			}
		}

		s.mu.Lock()
		s.running = false
		s.next = completed.Add(s.cfg.interval)
		s.mu.Unlock()
	}
}

func (s *scheduler) probeModels(ctx context.Context) []checkResult {
	results := make([]checkResult, len(s.cfg.models))
	jobs := make(chan int, len(results))
	for i := range results {
		jobs <- i
	}
	close(jobs)

	var workers sync.WaitGroup
	for i := 0; i < min(maxParallelModels, len(results)); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				results[index] = s.gateway.check(ctx, s.cfg.apiKey, s.cfg.models[index])
			}
		}()
	}
	workers.Wait()
	return results
}

func (s *scheduler) snapshot(page int) historySnapshot {
	return s.snapshotForGroup(page, 0)
}

func (s *scheduler) snapshotForGroup(page int, groupID int64) historySnapshot {
	s.mu.RLock()
	running, next := s.running, s.next
	s.mu.RUnlock()
	records, page, total := s.history.groupPage(time.Now().Add(-s.cfg.window), page, groupID)
	data := historySnapshot{
		Models: s.cfg.models, IntervalSeconds: s.cfg.interval.Seconds(), HistoryWindowSeconds: s.cfg.window.Seconds(),
		Running: running, Records: records, Page: page, PageSize: historyPageSize, TotalRuns: total,
	}
	if groupID > 0 {
		data.Group = strconv.FormatInt(groupID, 10)
	}
	if s.listGroups != nil {
		groups, _ := s.listGroups()
		for _, group := range groups {
			data.Groups = append(data.Groups, reportGroup{ID: group.ID, Name: group.Name})
		}
	}
	if !running {
		data.NextRunAt = &next
	}
	return data
}
